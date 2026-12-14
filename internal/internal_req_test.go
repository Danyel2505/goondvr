package internal

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/server"
)

func useConfig(t testing.TB) {
	t.Helper()
	old := server.Config
	server.Config = &entity.Config{}
	t.Cleanup(func() { server.Config = old })
}

// serve answers every request with body and the given type (and length).
func serve(t testing.TB, status int, contentType string, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// segment is a video segment of the size of a live one, with the words that the
// page checks look for planted in it: it is data, not a page.
func segment(size int) []byte {
	b := bytes.Repeat([]byte{0x47, 0x1f, 0xff, 0x10}, size/4)
	copy(b[size/2:], "cf_chl_ Verify your age <title>Just a moment...</title>")
	return b
}

// BenchmarkGetBytesSegment is what each recording channel does every couple of
// seconds: download one segment.
func BenchmarkGetBytesSegment(b *testing.B) {
	useConfig(b)
	srv := serve(b, 200, "video/mp2t", bytes.Repeat([]byte{0x47, 0x1f, 0xff, 0x10}, 2<<18))
	req := NewMediaReq()
	b.ReportAllocs()
	b.SetBytes(2 << 20)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := req.GetBytes(context.Background(), srv.URL)
		if err != nil || len(got) != 2<<20 {
			b.Fatalf("len %d, err %v", len(got), err)
		}
	}
}

// A video segment is never scanned for the text of a challenge or age page (it
// used to be copied, lower-cased and searched seven times: megabytes of garbage
// and milliseconds per segment of every channel), but it still comes back whole.
func TestSegmentsAreNotTakenForPages(t *testing.T) {
	useConfig(t)
	seg := segment(3 << 20)
	srv := serve(t, 200, "video/mp2t", seg)
	got, err := NewMediaReq().GetBytes(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("a segment that contains the words of a page was refused: %v", err)
	}
	if !bytes.Equal(got, seg) {
		t.Fatal("the segment came back changed")
	}
}

func TestChallengeAndAgePagesAreStillDetected(t *testing.T) {
	useConfig(t)
	pad := bytes.Repeat([]byte("<p>x</p>"), 20000) // a page of ~160 KB
	cases := []struct {
		name   string
		status int
		body   []byte
		want   error
	}{
		{"challenge", 403, []byte("<html><head><title>Just a moment...</title></head></html>"), ErrCloudflareBlocked},
		{"challenge script at the end of a big page", 200, append(append([]byte("<html><body>"), pad...), "<script src=/cdn-cgi/challenge-platform/h></script></body></html>"...), ErrCloudflareBlocked},
		{"age", 200, []byte("<html><body>Verify your age</body></html>"), ErrAgeVerification},
	}
	for _, c := range cases {
		srv := serve(t, c.status, "text/html; charset=utf-8", c.body)
		if _, err := NewReq().GetBytes(context.Background(), srv.URL); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
		if _, err := NewReq().Get(context.Background(), srv.URL); !errors.Is(err, c.want) {
			t.Errorf("%s (Get): got %v, want %v", c.name, err, c.want)
		}
	}
}

// Every channel used to open its own connections to the site for its page requests.
func TestPageRequestsShareTheirConnections(t *testing.T) {
	useConfig(t)
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) }))
	srv.EnableHTTP2 = true
	srv.Listener = &countingListener{Listener: srv.Listener, n: &conns}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	if _, err := NewReq().GetBytes(context.Background(), srv.URL); err != nil { // the first one finds the connection ready for the others
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ { // thirty channels, each with its own Req
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := NewReq().GetBytes(context.Background(), srv.URL); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := conns.Load(); n > 3 {
		t.Fatalf("30 page clients opened %d connections", n)
	}
}

type countingListener struct {
	net.Listener
	n *atomic.Int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.n.Add(1)
	}
	return c, err
}

// A 403 is still counted as a private show, but it carries what the site said (who answered and the
// first words), and the request is written to the log file with its code, never with its query.
func TestA403CarriesWhoAnsweredAndGoesToTheLogFile(t *testing.T) {
	useConfig(t)
	path := filepath.Join(t.TempDir(), "goondvr.log")
	oldOut := log.Writer()
	defer func() { log.SetOutput(oldOut); fileLog = nil }()
	if _, err := StartLogFile(path); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html>Access denied</html>"))
	}))
	defer srv.Close()
	_, err := NewReq().GetBytes(context.Background(), srv.URL+"/api/room/someone/?token=SECRET")
	if !errors.Is(err, ErrPrivateStream) {
		t.Fatalf("err = %v", err)
	}
	if d := Detail(err); !strings.Contains(d, "HTTP 403") || !strings.Contains(d, `server="cloudflare"`) || !strings.Contains(d, "Access denied") {
		t.Fatalf("detail = %q", d)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	if !strings.Contains(s, "/api/room/someone/ -> 403") || !strings.Contains(s, "blocked=") || strings.Contains(s, "SECRET") {
		t.Fatalf("log file: %q", s)
	}
}

// A 403 is told apart from a private show (ErrForbidden), and still matches ErrPrivateStream for
// the code that has always taken it for one.
func TestA403IsForbiddenAndStillMatchesPrivate(t *testing.T) {
	var err error = forbidden{}
	if !errors.Is(err, ErrForbidden) || !errors.Is(err, ErrPrivateStream) || errors.Is(err, ErrCloudflareBlocked) {
		t.Fatal("a 403 must match ErrForbidden and ErrPrivateStream only")
	}
	if errors.Is(ErrPrivateStream, ErrForbidden) {
		t.Fatal("a real private show is not forbidden")
	}
}

// A room that is banned, deleted or closed to the viewer's region says it with a 403 and a JSON
// reason: that is "there is no such channel for you", not a refusal to try again. The video server's
// "w3: Forbidden" and the page of a challenge are still refusals.
func TestABanned403IsNotFoundAndAnOtherOneStaysARefusal(t *testing.T) {
	useConfig(t)
	for _, c := range []struct {
		body string
		gone bool
	}{
		{`{"status":403,"detail":"This room has been banned.","code":"access-denied"}`, true},
		{`{"status":403,"detail":"Room is deleted","code":"access-denied"}`, true},
		{`{"status":403,"detail":"This room is not available to your region or gender.","code":"access-denied"}`, true},
		{`w3: Forbidden`, false},
		{`{"status":403,"detail":"something else","code":"access-denied"}`, false},
		{`error code: 1020`, false},
	} {
		srv := serve(t, 403, "application/json", []byte(c.body))
		_, err := NewReq().GetBytes(context.Background(), srv.URL+"/api/chatvideocontext/x/")
		got := ChannelNotFound(err)
		if c.gone {
			if !errors.Is(got, ErrChannelNotFound) || errors.Is(got, ErrForbidden) || errors.Is(got, ErrPrivateStream) || errors.Is(got, ErrNotFound) {
				t.Fatalf("%s: err = %v", c.body, got)
			}
			if d := Detail(got); d == "" || !strings.Contains(c.body, d) {
				t.Fatalf("%s: detail = %q", c.body, d)
			}
		} else if !errors.Is(got, ErrForbidden) || errors.Is(got, ErrChannelNotFound) {
			t.Fatalf("%s: err = %v", c.body, got)
		}
	}
}

// The address of a request that fails carries a token; the error that reaches the console and the
// log file must not.
func TestAFailedRequestDoesNotShowTheQueryOfItsAddress(t *testing.T) {
	useConfig(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close() // nothing listens any more: the connection fails
	for _, get := range []func(*Req) error{
		func(r *Req) error {
			_, err := r.GetBytes(context.Background(), addr+"/v1/llhls.m3u8?token=SECRET&x=1")
			return err
		},
		func(r *Req) error {
			_, err := r.RedirectLocation(context.Background(), addr+"/v1/a?token=SECRET")
			return err
		},
	} {
		err := get(NewMediaReq())
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "/v1/") {
			t.Fatalf("err = %v", err)
		}
	}
}
