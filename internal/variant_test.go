package internal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/server"
)

// reset puts the variant state back as a program that has not searched yet.
func resetVariants(t *testing.T) {
	t.Helper()
	chosen.Store(nil)
	variantFail = time.Time{}
	t.Cleanup(func() { chosen.Store(nil); variantFail = time.Time{} })
}

// A server that refuses what is not made like a browser (here: by its User-Agent).
func picky(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "Mozilla/") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("w3: Forbidden"))
			return
		}
		_, _ = w.Write([]byte("#EXTM3U"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAVariantAsksForOneFamilyOfAddresses(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		v    *Variant
		want string
	}{{nil, "tcp"}, {&Variant{Family: 4}, "tcp4"}, {&Variant{Family: 6}, "tcp6"}, {&Variant{Browser: true}, "tcp"}} {
		if got := variantNetwork(WithVariant(ctx, c.v), "tcp"); got != c.want {
			t.Errorf("%+v: %s, want %s", c.v, got, c.want)
		}
	}
	if got := variantNetwork(WithVariant(ctx, &Variant{Family: 4}), "udp"); got != "udp" {
		t.Errorf("udp became %s", got)
	}
}

func TestTheRequestsOfAVariantReallyGoOutOverThatFamily(t *testing.T) {
	useConfig(t)
	resetVariants(t)
	srv := picky(t) // listens on 127.0.0.1: IPv4 only
	if _, err := NewMediaReq().Get(WithVariant(context.Background(), &Variant{Name: "v6", Family: 6, Browser: true}), srv.URL+"/a.m3u8"); err == nil {
		t.Fatal("an IPv6-only request reached an IPv4 address")
	}
	if _, err := NewMediaReq().Get(WithVariant(context.Background(), &Variant{Name: "v4", Family: 4, Browser: true}), srv.URL+"/a.m3u8"); err != nil {
		t.Fatalf("IPv4: %v", err)
	}
}

func TestTheBrowserVariantIsWhatTheServerAcceptsAndWhatWorksIsKept(t *testing.T) {
	useConfig(t)
	resetVariants(t)
	srv := picky(t)
	url := srv.URL + "/v1/edge/streams/origin.x/llhls.m3u8"

	if _, err := NewMediaReq().Get(context.Background(), url); !errors.Is(err, ErrForbidden) || !errors.Is(err, ErrPrivateStream) {
		t.Fatalf("plain: %v", err)
	}
	var tried []string
	name, ok := FindVariant(context.Background(), func(ctx context.Context) error {
		tried = append(tried, VariantName(ctx))
		_, err := NewMediaReq().Get(ctx, url)
		return err
	})
	if !ok || name != "browser headers" || len(tried) != 1 {
		t.Fatalf("name=%q ok=%v tried=%v", name, ok, tried)
	}
	// From now on every request is made that way, with no search.
	if _, err := NewMediaReq().Get(context.Background(), url); err != nil {
		t.Fatalf("after the search: %v", err)
	}
	// A User-Agent of the settings is not replaced.
	server.Config.UserAgent = "Custom/1.0"
	if _, err := NewMediaReq().Get(context.Background(), url); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the User-Agent of the settings was replaced: %v", err)
	}
}

func TestTheSearchTriesEveryVariantOnceThenWaits(t *testing.T) {
	resetVariants(t)
	var tried []string
	refuse := func(ctx context.Context) error { tried = append(tried, VariantName(ctx)); return ErrForbidden }
	if name, ok := FindVariant(context.Background(), refuse); ok || name != "" {
		t.Fatal("found a variant where none works")
	}
	if len(tried) != len(variants) {
		t.Fatalf("tried %v", tried)
	}
	if chosen.Load() != nil {
		t.Fatal("a variant was kept without working")
	}
	tried = nil
	FindVariant(context.Background(), refuse) // right after: it waits
	if len(tried) != 0 {
		t.Fatalf("searched again at once: %v", tried)
	}
}

func TestAnAnswerThatIsNotForbiddenEndsTheSearch(t *testing.T) {
	resetVariants(t)
	n := 0
	_, ok := FindVariant(context.Background(), func(ctx context.Context) error { n++; return ErrChannelOffline })
	if ok || n != 1 {
		t.Fatalf("ok=%v after %d tries", ok, n)
	}
	if !variantFail.IsZero() {
		t.Fatal("no verdict must not start the wait")
	}
}

func TestAKeptVariantIsDroppedWhenAnotherWorks(t *testing.T) {
	resetVariants(t)
	chosen.Store(&variants[1]) // IPv4 only, which stopped working
	var tried []string
	name, ok := FindVariant(context.Background(), func(ctx context.Context) error {
		tried = append(tried, VariantName(ctx))
		if VariantName(ctx) == "" {
			return nil // the plain way works again
		}
		return ErrForbidden
	})
	if !ok || name != "the plain way" || chosen.Load() != nil || len(tried) != 1 {
		t.Fatalf("name=%q ok=%v chosen=%v tried=%v", name, ok, chosen.Load(), tried)
	}
}
