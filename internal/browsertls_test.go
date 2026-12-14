package internal

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func resetBrowserState(t *testing.T) {
	t.Helper()
	reset := func() {
		helloIdx.Store(0)
		helloConfirmed.Store(false)
		helloNextSearch.Store(0)
		stdUntil.Store(0)
		seenTLS.Range(func(k, _ any) bool { seenTLS.Delete(k); return true })
	}
	reset()
	t.Cleanup(reset)
	old := isVideoHost
	isVideoHost = func(string) bool { return true }
	t.Cleanup(func() { isVideoHost = old })
}

// grease says whether a hello carries a GREASE value among its cipher suites, which browsers send
// and Go's own client does not.
func grease(ci *tls.ClientHelloInfo) bool {
	for _, c := range ci.CipherSuites {
		if c&0x0f0f == 0x0a0a && c>>8 == c&0xff {
			return true
		}
	}
	return false
}

// serverRefusing is a TLS server that answers like the video servers do ("403 w3: Forbidden") to the
// hellos that refuse says so, and "ok <HTTP major version>" to the others. hits counts the requests.
func serverRefusing(t *testing.T, h2 bool, refuse func(*tls.ClientHelloInfo) bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var verdict sync.Map // remote address -> refused
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if v, _ := verdict.Load(r.RemoteAddr); v == true {
			w.Header().Set("Server", "MMCDN LIVE")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("w3: Forbidden"))
			return
		}
		fmt.Fprintf(w, "ok %d ua=%s", r.ProtoMajor, r.Header.Get("User-Agent"))
	}))
	srv.EnableHTTP2 = h2
	srv.TLS = &tls.Config{
		NextProtos: []string{"http/1.1"},
		GetConfigForClient: func(ci *tls.ClientHelloInfo) (*tls.Config, error) {
			verdict.Store(ci.Conn.RemoteAddr().String(), refuse(ci))
			return nil, nil
		},
	}
	if h2 {
		srv.TLS.NextProtos = []string{"h2", "http/1.1"}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &hits
}

// The video servers are asked with the hello of a browser: a server that refuses what has no GREASE
// refuses the ordinary client and lets the program through, over HTTP/2 when it offers it and over
// HTTP/1.1 when it does not.
func TestVideoRequestsGoOutWithABrowserHello(t *testing.T) {
	useConfig(t)
	resetBrowserState(t)
	for _, h2 := range []bool{true, false} {
		srv, _ := serverRefusing(t, h2, func(ci *tls.ClientHelloInfo) bool { return !grease(ci) })
		plain := &http.Client{Transport: CreateTransport()}
		if resp, err := plain.Get(srv.URL); err != nil || resp.StatusCode != 403 {
			t.Fatalf("h2=%v: the ordinary client must be refused: %v %v", h2, resp, err)
		}
		req := NewMediaReq()
		for i := 0; i < 2; i++ { // the second one reuses what the first learned about the server
			got, err := req.GetBytes(context.Background(), srv.URL+"/v1/llhls.m3u8")
			want := "ok 1"
			if h2 {
				want = "ok 2"
			}
			if err != nil || !strings.HasPrefix(string(got), want) || !strings.Contains(string(got), "ua=Mozilla/5.0") {
				t.Fatalf("h2=%v try %d: %q %v", h2, i, got, err)
			}
		}
		if !helloConfirmed.Load() || helloIdx.Load() != 0 {
			t.Fatalf("chrome was accepted at once: idx=%d confirmed=%v", helloIdx.Load(), helloConfirmed.Load())
		}
	}
}

// When the first browser is refused the others are asked and the one that is accepted is kept for
// the next requests, which then do not ask again.
func TestAnotherBrowserIsFoundWhenTheFirstIsRefused(t *testing.T) {
	useConfig(t)
	resetBrowserState(t)
	// refuses the hello of Chrome 133 (it offers X25519MLKEM768, 0x11ec), accepts that of Firefox
	srv, hits := serverRefusing(t, true, func(ci *tls.ClientHelloInfo) bool {
		for _, c := range ci.SupportedCurves {
			if c == 0x11ec {
				return true
			}
		}
		return false
	})
	req := NewMediaReq()
	got, err := req.GetBytes(context.Background(), srv.URL+"/a.m3u8")
	if err != nil || !strings.HasPrefix(string(got), "ok") {
		t.Fatalf("%q %v", got, err)
	}
	if helloIdx.Load() != 1 || !helloConfirmed.Load() {
		t.Fatalf("idx=%d confirmed=%v: firefox should be kept", helloIdx.Load(), helloConfirmed.Load())
	}
	n := hits.Load()
	if _, err := req.GetBytes(context.Background(), srv.URL+"/b.m3u8"); err != nil || hits.Load() != n+1 {
		t.Fatalf("the next request must be one request: hits %d -> %d, %v", n, hits.Load(), err)
	}
}

// When no hello is accepted the answer is still the 403 (a refusal, not a crash), and the search is not
// repeated for the next requests.
func TestWhenNoBrowserIsAcceptedTheSearchIsNotRepeated(t *testing.T) {
	useConfig(t)
	resetBrowserState(t)
	srv, hits := serverRefusing(t, true, func(*tls.ClientHelloInfo) bool { return true })
	req := NewMediaReq()
	if _, err := req.GetBytes(context.Background(), srv.URL+"/a.m3u8"); !errorsIsForbidden(err) {
		t.Fatalf("err = %v", err)
	}
	first := hits.Load()
	if first != int32(len(browsers)) {
		t.Fatalf("the first request asked %d times, want one per browser (%d)", first, len(browsers))
	}
	if _, err := req.GetBytes(context.Background(), srv.URL+"/b.m3u8"); !errorsIsForbidden(err) || hits.Load() != first+1 {
		t.Fatalf("the next one must ask once: hits %d -> %d, %v", first, hits.Load(), err)
	}
	if helloConfirmed.Load() {
		t.Fatal("nothing was accepted")
	}
}

func errorsIsForbidden(err error) bool {
	return err != nil && strings.Contains(err.Error(), "forbidden")
}

// Only the video servers are asked the browser way; everything else keeps the ordinary client.
func TestOnlyTheVideoServersAreAskedTheBrowserWay(t *testing.T) {
	for host, want := range map[string]bool{
		"edge12-aus.live.mmcdn.com": true, "mmcdn.com": true, "EDGE1.MMCDN.COM": true,
		"chaturbate.com": false, "mmcdn.com.example.org": false, "notmmcdn.com": false, "127.0.0.1": false,
	} {
		if got := isVideoHost(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	useConfig(t)
	srv, _ := serverRefusing(t, true, func(ci *tls.ClientHelloInfo) bool { return !grease(ci) })
	if _, err := NewMediaReq().GetBytes(context.Background(), srv.URL); !errorsIsForbidden(err) { // 127.0.0.1 is not one
		t.Fatalf("a request to another server must stay ordinary: %v", err)
	}
}

// A refused connection says nothing about the browser way: the error is the error, nothing is kept.
func TestARefusedConnectionDoesNotSwitchToTheOrdinaryWay(t *testing.T) {
	useConfig(t)
	resetBrowserState(t)
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := NewMediaReq().GetBytes(context.Background(), url); err == nil {
		t.Fatal("nobody listens")
	}
	if stdUntil.Load() != 0 {
		t.Fatal("a refused connection must not send the next requests the ordinary way")
	}
}

// If the TLS hello of the browser is not even answered the request is made the ordinary way, and that is kept for a while.
func TestWhenTheBrowserHelloIsNotAnsweredTheOrdinaryWayIsUsed(t *testing.T) {
	useConfig(t)
	resetBrowserState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("plain")) // not TLS at all: the browser hello cannot be answered... and neither can the ordinary one
	}))
	defer srv.Close()
	url := "https://" + strings.TrimPrefix(srv.URL, "http://")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := NewMediaReq().GetBytes(ctx, url); err == nil {
		t.Fatal("a server that does not speak TLS cannot answer")
	}
	if stdUntil.Load() <= time.Now().Unix() {
		t.Fatal("the ordinary way must be kept for a while after the browser way failed to connect")
	}
}
