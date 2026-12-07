package internal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func shortPace(t *testing.T, base time.Duration) {
	t.Helper()
	ob, om, os_, oe := paceBase, paceMax, paceStep, paceEase
	paceBase, paceMax, paceStep, paceEase = base, 8*base, 4*base, 6*base
	t.Cleanup(func() { paceBase, paceMax, paceStep, paceEase = ob, om, os_, oe })
}

func newTestPacer() *pacer { return &pacer{gap: paceBase} }

// queue puts n requests in line for p; they are cancelled and awaited when the test ends,
// before shortPace restores the limits they read.
func queue(t *testing.T, p *pacer, host string, n int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = p.wait(ctx, host) }()
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
}

func TestPacerSpacesTheRequestsAndTheFirstOneIsFree(t *testing.T) {
	shortPace(t, 40*time.Millisecond)
	p := newTestPacer()
	start := time.Now()
	var mu sync.Mutex
	var at []time.Duration
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.wait(context.Background(), "h"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			at = append(at, time.Since(start))
			mu.Unlock()
		}()
	}
	wg.Wait()
	if last := maxDur(at); last < 5*40*time.Millisecond-10*time.Millisecond || last > 5*40*time.Millisecond+250*time.Millisecond {
		t.Fatalf("six requests should take about five gaps, took %v", last)
	}
	if first := minDur(at); first > 30*time.Millisecond {
		t.Fatalf("the first request must not wait: %v", first)
	}
}

func maxDur(d []time.Duration) (m time.Duration) {
	for _, x := range d {
		m = max(m, x)
	}
	return
}
func minDur(d []time.Duration) time.Duration {
	m := d[0]
	for _, x := range d {
		if x < m {
			m = x
		}
	}
	return m
}

func TestUrgentDoesNotWaitInLineAndCancelledStops(t *testing.T) {
	shortPace(t, 100*time.Millisecond)
	p := newTestPacer()
	queue(t, p, "h", 5) // a line of 400 ms
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	if err := p.wait(Urgent(context.Background()), "h"); err != nil || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("an urgent request went to the back of the line: %v %v", time.Since(start), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start = time.Now()
	if err := p.wait(ctx, "h"); err == nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("a cancelled request must stop waiting: %v %v", time.Since(start), err)
	}
}

func TestPacerSlowsDownOnBlocksAndComesBack(t *testing.T) {
	shortPace(t, 20*time.Millisecond) // step 80 ms, ease 120 ms, max 160 ms
	p := newTestPacer()
	for i := 0; i < 50; i++ { // a burst of blocks counts once
		p.blocked("h")
	}
	if p.gap != 40*time.Millisecond {
		t.Fatalf("a burst of blocks must double the gap once: %v", p.gap)
	}
	time.Sleep(100 * time.Millisecond)
	p.blocked("h")
	time.Sleep(100 * time.Millisecond)
	p.blocked("h")
	time.Sleep(100 * time.Millisecond)
	p.blocked("h")
	if p.gap > paceMax || p.gap < 4*paceBase {
		t.Fatalf("the gap keeps doubling up to the limit: %v", p.gap)
	}
	time.Sleep(6 * paceEase) // quiet: back to normal
	_ = p.wait(context.Background(), "h")
	if p.gap != paceBase {
		t.Fatalf("the gap must shrink back: %v", p.gap)
	}
}

func TestMediaRequestsAreNeverSpacedOut(t *testing.T) {
	shortPace(t, time.Second)
	queue(t, pacerFor("media.test"), "media.test", 3) // a line of seconds
	time.Sleep(10 * time.Millisecond)
	start := time.Now()
	if err := NewMediaReq().paceWait(context.Background(), "media.test"); err != nil || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("media waited %v: %v", time.Since(start), err)
	}
}

// A page request takes one place in line, not one in CreateRequest and another in DoRequest.
func TestAPageRequestTakesOnePlace(t *testing.T) {
	useConfig(t)
	shortPace(t, 100*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(srv.Close)
	req := NewReq()
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := req.Get(context.Background(), srv.URL); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if d := time.Since(start); d < 350*time.Millisecond || d > 800*time.Millisecond {
		t.Fatalf("five requests should take about four gaps (400 ms): %v", d)
	}
}

// A block seen by a page request slows the whole host down.
func TestACloudflareBlockSlowsTheHost(t *testing.T) {
	useConfig(t)
	shortPace(t, 20*time.Millisecond)
	srv := serve(t, 403, "text/html; charset=utf-8", []byte("<html><title>Just a moment...</title></html>"))
	host := hostOf(srv.URL)
	pacers.Delete(host)
	if _, err := NewReq().Get(context.Background(), srv.URL); err == nil {
		t.Fatal("expected a block")
	}
	if g := pacerFor(host).gap; g != 40*time.Millisecond {
		t.Fatalf("gap after a block: %v", g)
	}
}

// The first look at a channel that was just added skips the line, but only for its first
// requests: a run that goes on for hours does not keep a place at the front.
func TestUrgentForSkipsTheLineOnlyForTheFirstRequests(t *testing.T) {
	shortPace(t, 100*time.Millisecond)
	p := newTestPacer()
	queue(t, p, "h", 5) // a line of 500 ms
	time.Sleep(20 * time.Millisecond)
	ctx := UrgentFor(context.Background(), 2)
	for i := 0; i < 2; i++ {
		start := time.Now()
		if err := p.wait(ctx, "h"); err != nil || time.Since(start) > 50*time.Millisecond {
			t.Fatalf("request %d of the urgent look waited %v: %v", i+1, time.Since(start), err)
		}
	}
	start := time.Now()
	c, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if err := p.wait(c, "h"); err == nil {
		t.Fatalf("the third request must wait in line (waited %v)", time.Since(start))
	}
}
