package internal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/server"
)

func freshLink(t *testing.T) {
	t.Helper()
	ResetLinkForTest()
	t.Cleanup(ResetLinkForTest)
}

func level() int {
	link.mu.Lock()
	link.at = time.Time{} // do not wait for the cache of a second
	link.mu.Unlock()
	return Link().Level
}

// An ordinary connection gets exactly what the program always did.
func TestOrdinaryLinkKeepsTheOldWaits(t *testing.T) {
	freshLink(t)
	p := Link()
	if p.Level != 0 || p.Timeout != 10*time.Second || p.SegTimeout != 10*time.Second || p.Attempts != 3 ||
		p.RetryDelay != 600*time.Millisecond || p.Parallel != 1 || p.Stall != 0 {
		t.Fatalf("level 0 changed: %+v", p)
	}
}

func TestFailuresRaiseTheLevelAndTimeLowersIt(t *testing.T) {
	freshLink(t)
	LinkFailure()
	if got := level(); got != 1 {
		t.Fatalf("one failure: level %d, want 1", got)
	}
	LinkFailure()
	LinkFailure()
	if got := level(); got != 2 {
		t.Fatalf("a burst of failures: level %d, want 2", got)
	}
	// 3 minutes later the burst is over but the failures are still remembered
	link.mu.Lock()
	for i := range link.fails {
		link.fails[i] = time.Now().Add(-3 * time.Minute)
	}
	link.mu.Unlock()
	if got := level(); got != 1 {
		t.Fatalf("after the burst: level %d, want 1", got)
	}
	// 11 minutes later nothing is remembered
	link.mu.Lock()
	for i := range link.fails {
		link.fails[i] = time.Now().Add(-11 * time.Minute)
	}
	link.mu.Unlock()
	if got := level(); got != 0 {
		t.Fatalf("after 11 minutes: level %d, want 0", got)
	}
}

func TestHighLatencyRaisesTheLevelOnlyWithEnoughSamples(t *testing.T) {
	freshLink(t)
	for i := 0; i < 15; i++ {
		LinkLatency(900 * time.Millisecond)
	}
	if got := level(); got != 0 {
		t.Fatalf("15 samples are not enough: level %d", got)
	}
	LinkLatency(900 * time.Millisecond)
	if got := level(); got != 1 {
		t.Fatalf("16 slow samples: level %d, want 1", got)
	}
	// the link gets fast again: 32 quick samples push the slow ones out
	for i := 0; i < 32; i++ {
		LinkLatency(60 * time.Millisecond)
	}
	if got := level(); got != 0 {
		t.Fatalf("fast samples: level %d, want 0", got)
	}
}

func TestOldLatenciesAreNotHeard(t *testing.T) {
	freshLink(t)
	for i := 0; i < 20; i++ {
		LinkLatency(900 * time.Millisecond)
	}
	link.mu.Lock()
	for i := range link.lat {
		link.lat[i].at = time.Now().Add(-6 * time.Minute)
	}
	link.mu.Unlock()
	if got := level(); got != 0 {
		t.Fatalf("latencies of 6 minutes ago kept the level at %d", got)
	}
}

type hangReader struct{ unblock chan struct{} }

func (h hangReader) Read([]byte) (int, error) { <-h.unblock; return 0, errors.New("closed") }
func (h hangReader) Close() error             { return nil }

func TestStallBodyGivesUpASilentDownload(t *testing.T) {
	cancelled := make(chan struct{})
	hr := hangReader{unblock: cancelled}
	sb := newStallBody(hr, 50*time.Millisecond, func() { close(cancelled) })
	start := time.Now()
	_, err := sb.Read(make([]byte, 8))
	if !errors.Is(err, errStalled) {
		t.Fatalf("error %v, want errStalled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

func TestStallBodyLetsASlowButMovingDownloadFinish(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 6; i++ {
			w.Write([]byte("0123456789"))
			w.(http.Flusher).Flush()
			time.Sleep(40 * time.Millisecond) // 240 ms in all, with a stall limit of 150 ms
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := readBody(&http.Response{Body: newStallBody(resp.Body, 150*time.Millisecond, cancel), ContentLength: -1})
	if err != nil || len(b) != 60 {
		t.Fatalf("got %d bytes, err %v", len(b), err)
	}
}

// A request to a video server that stalls is given up at the level's stall time, noted as a failure of
// the link, and the connections not in use are dropped.
func TestMediaRequestThatStallsFailsFastAndIsNoted(t *testing.T) {
	freshLink(t)
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	table := linkLevels
	table[1].Stall = 150 * time.Millisecond
	table[1].SegTimeout = 5 * time.Second
	defer SetLinkForTest(1, &table)()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("first bytes"))
		w.(http.Flusher).Flush()
		select { // then nothing
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	start := time.Now()
	_, err := NewMediaReq().GetBytes(context.Background(), srv.URL+"/seg_1.ts")
	if !errors.Is(err, errStalled) {
		t.Fatalf("error %v, want errStalled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the stalled download was held for %v", time.Since(start))
	}
	link.mu.Lock()
	n := len(link.fails)
	link.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d failures noted, want 1", n)
	}
}

// What the caller gives up (a paused channel) is not a failure of the link.
func TestCancelledRequestIsNotAFailureOfTheLink(t *testing.T) {
	freshLink(t)
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, err := NewMediaReq().GetBytes(ctx, srv.URL+"/seg_1.ts")
	if err == nil || !strings.Contains(err.Error(), "context") {
		t.Fatalf("error %v", err)
	}
	link.mu.Lock()
	n := len(link.fails)
	link.mu.Unlock()
	if n != 0 {
		t.Fatalf("a cancelled request counted as %d failure(s) of the link", n)
	}
}

// The latency heard is the time of the playlists of a video server.
func TestMediaPlaylistsFeedTheLatency(t *testing.T) {
	freshLink(t)
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.Write([]byte("#EXTM3U\n"))
	}))
	defer srv.Close()
	if _, err := NewMediaReq().Get(context.Background(), srv.URL+"/playlist.m3u8"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMediaReq().GetBytes(context.Background(), srv.URL+"/seg_1.ts"); err != nil {
		t.Fatal(err)
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if len(link.lat) != 1 || link.lat[0].d < 25*time.Millisecond {
		t.Fatalf("latencies heard: %+v (the segment must not count)", link.lat)
	}
}

// An error page of the CDN must not end up in a recording as if it were a segment.
func TestMediaErrorPagesAreErrorsNotVideo(t *testing.T) {
	freshLink(t)
	old := server.Config
	server.Config = &entity.Config{}
	defer func() { server.Config = old }()
	for status, want := range map[int]error{502: nil, 503: nil, 410: ErrNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte("<html>bad gateway</html>"))
		}))
		b, err := NewMediaReq().GetBytes(context.Background(), srv.URL+"/seg_1.ts")
		srv.Close()
		if err == nil || len(b) != 0 {
			t.Fatalf("status %d: got %d bytes and error %v", status, len(b), err)
		}
		if want != nil && !errors.Is(err, want) {
			t.Fatalf("status %d: error %v, want %v", status, err, want)
		}
	}
}
