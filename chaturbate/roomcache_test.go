package chaturbate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
)

func roomServer(t *testing.T, body string, delay time.Duration) (*atomic.Int32, string) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(delay)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := server.Config
	server.Config = &entity.Config{Domain: srv.URL + "/"}
	t.Cleanup(func() { server.Config = old })
	rooms.mu.Lock()
	rooms.m = nil
	rooms.mu.Unlock()
	return &hits, srv.URL + "/api/chatvideocontext/x/"
}

// A probe that finds the channel on the air and the fetch of the stream that follows ask the site once.
func TestAChannelOnTheAirIsAskedOnceForTheProbeAndTheStream(t *testing.T) {
	hits, u := roomServer(t, `{"room_status":"public","hls_source":"https://x/a.m3u8"}`, 0)
	for i := 0; i < 3; i++ {
		if _, err := fetchRoom(context.Background(), internal.NewReq(), u, false); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests for an answer that is still good", hits.Load())
	}
}

// An "offline" answer is never reused: a channel resumed a moment later is looked at again.
func TestAnOfflineAnswerIsNotReused(t *testing.T) {
	hits, u := roomServer(t, `{"room_status":"offline","hls_source":""}`, 0)
	for i := 0; i < 3; i++ {
		fetchRoom(context.Background(), internal.NewReq(), u, false)
	}
	if hits.Load() != 3 {
		t.Fatalf("%d requests, want 3", hits.Load())
	}
}

// Callers that ask at the same moment share the request, and the answer stops being reused after a while.
func TestCallersAtTheSameMomentShareOneRequest(t *testing.T) {
	old := roomTTL
	roomTTL = 50 * time.Millisecond
	defer func() { roomTTL = old }()
	hits, u := roomServer(t, `{"hls_source":"https://x/a.m3u8"}`, 100*time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b, err := fetchRoom(context.Background(), internal.NewReq(), u, false); err != nil || b == "" {
				t.Error(b, err)
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Fatalf("%d requests for 6 callers", hits.Load())
	}
	time.Sleep(80 * time.Millisecond)
	fetchRoom(context.Background(), internal.NewReq(), u, false)
	if hits.Load() != 2 {
		t.Fatalf("an old answer was reused: %d requests", hits.Load())
	}
}

// If the caller that made the request is cancelled (a pause), the others are not told "cancelled".
func TestACancelledCallerDoesNotFailTheOthers(t *testing.T) {
	hits, u := roomServer(t, `{"hls_source":"https://x/a.m3u8"}`, 150*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := fetchRoom(ctx, internal.NewReq(), u, false); first <- err }()
	time.Sleep(30 * time.Millisecond)
	second := make(chan error, 1)
	go func() { _, err := fetchRoom(context.Background(), internal.NewReq(), u, false); second <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-first
	if err := <-second; err != nil {
		t.Fatalf("the second caller got %v", err)
	}
	if hits.Load() < 1 {
		t.Fatal("no request")
	}
}

// A probe wants a fresh answer: it does not read the one kept for the stream fetch, but leaves its own for it.
func TestAProbeIsAlwaysFreshButLeavesItsAnswerForTheStream(t *testing.T) {
	hits, u := roomServer(t, `{"room_status":"public","hls_source":"https://x/a.m3u8"}`, 0)
	for i := 0; i < 2; i++ {
		fetchRoom(context.Background(), internal.NewReq(), u, true)
	}
	if hits.Load() != 2 {
		t.Fatalf("a probe reused an answer: %d requests", hits.Load())
	}
	fetchRoom(context.Background(), internal.NewReq(), u, false)
	if hits.Load() != 2 {
		t.Fatalf("the stream fetch asked again: %d requests", hits.Load())
	}
}
