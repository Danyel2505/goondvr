package internal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func shortPace(t *testing.T, base time.Duration) {
	t.Helper()
	ob, om, os_, oe, of, ol, or, oa := paceBase, paceMax, paceStep, paceEase, paceForget, paceLog, paceRelaxMin, paceAsleep
	paceBase, paceMax, paceStep, paceEase, paceForget, paceLog, paceRelaxMin, paceAsleep = base, 8*base, 4*base, 6*base, 40*base, 100*base, 5*base, 50*base
	t.Cleanup(func() {
		paceBase, paceMax, paceStep, paceEase, paceForget, paceLog, paceRelaxMin, paceAsleep = ob, om, os_, oe, of, ol, or, oa
	})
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
	firstLog := p.lastLog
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
	if p.lastLog != firstLog {
		t.Fatal("the log must tell about blocks only once in a while")
	}
	// a long quiet (the clock is given, so the test does not sleep): back to the base gap, or to
	// paceRelaxMin when the floor had been that slow (see TestTheFloorDoesNotFallBelowTheLimitOnceItWasThatHigh)
	p.mu.Lock()
	p.easeLocked(p.lastBlock.Add(60 * paceForget))
	gap, want := p.gap, paceBase
	if p.peak >= paceRelaxMin {
		want = paceRelaxMin
	}
	p.mu.Unlock()
	if gap != want {
		t.Fatalf("the gap must shrink back after a long quiet: %v, want %v", gap, want)
	}
}

func TestPacerKeepsAFloorAfterABlockAndLowersItSlowly(t *testing.T) {
	shortPace(t, 20*time.Millisecond) // step 80 ms, ease 120 ms, forget 800 ms
	p := newTestPacer()
	p.blocked("h") // blocked at 20 ms: the gap doubles, the floor is as slow as the new gap
	if p.gap != 40*time.Millisecond || p.floor != 40*time.Millisecond {
		t.Fatalf("gap %v, floor %v", p.gap, p.floor)
	}
	t0 := p.lastBlock
	p.easeLocked(t0.Add(5 * paceEase))
	if p.gap != p.floor {
		t.Fatalf("the gap eases only down to the floor: gap %v, floor %v", p.gap, p.floor)
	}

	p.lastStep = time.Time{} // a block at the floor pace: the floor goes up, not down
	p.blocked("h")
	if p.floor != 80*time.Millisecond || p.gap != 80*time.Millisecond {
		t.Fatalf("gap %v, floor %v", p.gap, p.floor)
	}
	floor := p.floor
	p.easeLocked(p.lastBlock.Add(5 * paceEase))
	if p.gap != floor {
		t.Fatalf("the gap eases down to the new floor %v, not %v", floor, p.gap)
	}

	p.easeLocked(p.lastBlock.Add(paceForget)) // a quiet spell: the floor falls by a tenth, slowly
	if p.floor != 72*time.Millisecond || p.gap != p.floor {
		t.Fatalf("the floor must fall by a tenth: gap %v, floor %v", p.gap, p.floor)
	}
	p.easeLocked(p.lastBlock.Add(60 * paceForget)) // and in the end the site is trusted again
	if p.floor != paceBase || p.gap != paceBase {
		t.Fatalf("the floor must be forgotten in the end: gap %v, floor %v", p.gap, p.floor)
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

func TestTheLearnedPaceSurvivesARestart(t *testing.T) {
	shortPace(t, 20*time.Millisecond)
	setPaceFile := func(p string) { savedMu.Lock(); PaceFile = p; savedMu.Unlock() }
	setPaceFile(filepath.Join(t.TempDir(), "conf", "pace.json"))
	reset := func() { savedMu.Lock(); saved = nil; savedMu.Unlock(); pacers.Delete("restart.test") }
	reset()
	t.Cleanup(func() { setPaceFile(""); reset() })

	pacerFor("restart.test").blocked("restart.test") // blocked at 20 ms: floor 40 ms
	deadline := time.Now().Add(2 * time.Second)
	for {
		if b, err := os.ReadFile(PaceFile); err == nil && len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pace was not saved")
		}
		time.Sleep(5 * time.Millisecond)
	}

	reset() // "restart": nothing in memory, only the file
	p := pacerFor("restart.test")
	if p.floor != 40*time.Millisecond || p.gap != 40*time.Millisecond {
		t.Fatalf("after a restart: gap %v, floor %v", p.gap, p.floor)
	}
	p.easeLocked(time.Now().Add(60 * paceForget)) // a long time later it is forgotten, as without a restart
	if p.floor != paceBase || p.gap != paceBase {
		t.Fatalf("gap %v, floor %v", p.gap, p.floor)
	}
}

// The program being off is not a quiet spell: a block of yesterday still holds the floor at the start.
func TestTheTimeTheProgramWasOffDoesNotForgetTheLearnedPace(t *testing.T) {
	shortPace(t, 20*time.Millisecond)
	file := filepath.Join(t.TempDir(), "conf", "pace.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour).Unix()
	if err := os.WriteFile(file, []byte(`{"old.test":{"floor_ms":80,"at":`+strconv.FormatInt(old, 10)+`}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	savedMu.Lock()
	PaceFile, saved = file, nil
	savedMu.Unlock()
	pacers.Delete("old.test")
	t.Cleanup(func() { savedMu.Lock(); PaceFile, saved = "", nil; savedMu.Unlock(); pacers.Delete("old.test") })

	p := pacerFor("old.test")
	if p.floor != 80*time.Millisecond || p.gap != 80*time.Millisecond {
		t.Fatalf("a block of two days ago must still count at the start: gap %v, floor %v", p.gap, p.floor)
	}
	p.easeLocked(time.Now().Add(paceForget)) // it falls as usual from now on
	if p.floor != 72*time.Millisecond {
		t.Fatalf("floor %v", p.floor)
	}
}

// A floor that was as slow as paceRelaxMin is never lowered under it by itself; a lower one goes on to the base.
func TestTheFloorDoesNotFallBelowTheLimitOnceItWasThatHigh(t *testing.T) {
	shortPace(t, 20*time.Millisecond) // paceRelaxMin of the test = 100 ms
	p := newTestPacer()
	p.floor, p.peak, p.floorAt = 160*time.Millisecond, 160*time.Millisecond, time.Now()
	p.easeLocked(p.floorAt.Add(100 * paceForget))
	if p.floor != paceRelaxMin {
		t.Fatalf("the floor must stop at %v: %v", paceRelaxMin, p.floor)
	}
	q := newTestPacer()
	q.floor, q.peak, q.floorAt = 60*time.Millisecond, 60*time.Millisecond, time.Now()
	q.easeLocked(q.floorAt.Add(100 * paceForget))
	if q.floor != paceBase {
		t.Fatalf("a floor that was never that slow goes back to the base: %v", q.floor)
	}
}

func TestThePacerCountsTheRequestsThatWentOut(t *testing.T) {
	shortPace(t, 5*time.Millisecond)
	p := newTestPacer()
	for i := 0; i < 5; i++ {
		if err := p.wait(context.Background(), "h"); err != nil {
			t.Fatal(err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if n := p.sinceLocked(now, time.Minute); n != 5 {
		t.Fatalf("%d requests in the last minute, want 5", n)
	}
	if n := p.sinceLocked(now.Add(time.Hour), time.Minute); n != 0 {
		t.Fatalf("%d requests an hour later, want 0", n)
	}
}

func TestRequestsAlreadyWaitingSlowDownWhenTheGapGrows(t *testing.T) {
	shortPace(t, 20*time.Millisecond)
	paceEase = time.Hour // no easing while the test runs (shortPace puts it back)
	p := newTestPacer()
	out := make(chan time.Time, 6)
	for i := 0; i < 6; i++ { // six in line, 20 ms apart
		go func() { _ = p.wait(context.Background(), "h"); out <- time.Now() }()
	}
	prev := <-out // the first goes at once
	p.mu.Lock()
	p.gap, p.lastBlock, p.lastStep = 100*time.Millisecond, time.Now(), time.Now() // as after a block
	p.mu.Unlock()
	shortest := time.Hour
	for i := 0; i < 5; i++ { // all of them are awaited, so that none outlives the test
		at := <-out
		if d := at.Sub(prev); d < shortest {
			shortest = d
		}
		prev = at
	}
	if shortest < 80*time.Millisecond {
		t.Fatalf("the ones already waiting went out %v apart, want about 100 ms", shortest)
	}
}

// An optional request is not made while the line is long, and takes its turn when it is short; the
// ones that are not optional always wait their turn.
func TestAnOptionalRequestIsNotMadeWhileTheLineIsLong(t *testing.T) {
	shortPace(t, 100*time.Millisecond)
	old := paceLowLine
	paceLowLine = 3
	defer func() { paceLowLine = old }()
	p := newTestPacer()
	low := Low(context.Background())
	if err := p.wait(low, "h"); err != nil { // nobody waiting
		t.Fatalf("an optional request on an empty line: %v", err)
	}
	queue(t, p, "h", 6) // a line of 600 ms: more than 3 gaps
	time.Sleep(20 * time.Millisecond)
	if err := p.wait(low, "h"); !errors.Is(err, ErrBusy) {
		t.Fatalf("an optional request must not lengthen a long line: %v", err)
	}
	if err := p.wait(Urgent(low), "h"); err != nil {
		t.Fatalf("urgent wins over optional: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := p.wait(ctx, "h"); errors.Is(err, ErrBusy) {
		t.Fatal("a normal request is never refused for the length of the line")
	}
}

// A floor that fell and was blocked again falls more slowly the next time: the site keeps blocking that
// pace, and trying it again every half hour only costs a block (and the minute of silence after it).
func TestABlockedFloorThatFellFallsMoreSlowlyNextTime(t *testing.T) {
	shortPace(t, 20*time.Millisecond) // forget 800 ms
	p := newTestPacer()
	p.blocked("h") // floor 40 ms, which is the highest so far
	p.easeLocked(p.lastBlock.Add(paceForget))
	if p.floor != 36*time.Millisecond {
		t.Fatalf("the floor must fall by a tenth: %v", p.floor)
	}
	p.lastStep = time.Time{}
	p.blocked("h") // blocked at the pace it fell to
	if p.forget != 2*paceForget {
		t.Fatalf("the wait before the floor falls must double: %v", p.forget)
	}
	floor := p.floor
	p.easeLocked(p.lastBlock.Add(paceForget + paceForget/2)) // not enough any more
	if p.floor != floor {
		t.Fatalf("the floor must hold for the longer wait: %v, was %v", p.floor, floor)
	}
	p.easeLocked(p.lastBlock.Add(2 * paceForget))
	if p.floor != floor*9/10 {
		t.Fatalf("after the longer wait it falls a tenth: %v from %v", p.floor, floor)
	}
	for i := 0; i < 20; i++ { // it never goes past its limit
		p.lastStep = time.Time{}
		p.easeLocked(p.lastBlock.Add(paceForget))
		p.blocked("h")
	}
	if p.forget > paceForgetMax {
		t.Fatalf("the wait is limited to %v: %v", paceForgetMax, p.forget)
	}
}

func TestPaceSummarySaysTheStateOfTheLine(t *testing.T) {
	if got := PaceSummary("never-used.test"); !strings.Contains(got, "no page requests yet") {
		t.Fatal(got)
	}
	host := "summary.test"
	if err := NewReq().paceWait(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	got := PaceSummary(host)
	for _, want := range []string{"line to summary.test", "floor", "in the last minute", "in the last 5"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}

// A computer that sleeps for hours must not wake up with the floor forgotten.
func TestASleepOfHoursDoesNotForgetTheFloor(t *testing.T) {
	shortPace(t, 20*time.Millisecond) // paceAsleep of the test = 1 s, one step of the floor (paceForget) = 800 ms
	p := newTestPacer()
	now := time.Now()
	p.floor, p.gap, p.peak, p.floorAt, p.lastBlock, p.lastStep, p.last = 80*time.Millisecond, 80*time.Millisecond, 80*time.Millisecond, now, now, now, now
	p.easeLocked(now.Add(10 * time.Hour)) // the first request after ten hours without any
	if p.floor != 72*time.Millisecond {   // one step for the second that counts, not 100
		t.Fatalf("after a sleep of hours the floor is %v, want 72ms (the sleep counts for %v only)", p.floor, paceAsleep)
	}
	// and a quiet that is not a sleep still relaxes it as before
	q := newTestPacer()
	q.floor, q.gap, q.peak, q.floorAt, q.lastBlock, q.lastStep, q.last = 80*time.Millisecond, 80*time.Millisecond, 80*time.Millisecond, now, now, now, now
	q.easeLocked(now.Add(800 * time.Millisecond))
	if q.floor != 72*time.Millisecond {
		t.Fatalf("a normal quiet must still lower the floor: %v", q.floor)
	}
}

// The look at a channel that is on the air jumps the requests already waiting (it is video that is
// being lost), but the gap after the last request that went out is kept: the pace to the site is the same.
func TestASoonRequestGoesBeforeTheOnesWaitingButKeepsTheGap(t *testing.T) {
	shortPace(t, 40*time.Millisecond)
	p := newTestPacer()
	var mu sync.Mutex
	var order []string
	var at []time.Time
	var wg sync.WaitGroup
	run := func(name string, ctx context.Context) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p.wait(ctx, "h") == nil {
				mu.Lock()
				order, at = append(order, name), append(at, time.Now())
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < 6; i++ {
		run(fmt.Sprintf("q%d", i), context.Background())
		time.Sleep(time.Millisecond) // arrive in order
	}
	time.Sleep(60 * time.Millisecond) // the first two are out
	run("soon", Soon(context.Background()))
	wg.Wait()

	pos := -1
	for i, n := range order {
		if n == "soon" {
			pos = i
		}
	}
	if pos < 0 || pos > 3 {
		t.Fatalf("the soon request went out in position %d of %v, want among the first four", pos, order)
	}
	for i := 1; i < len(at); i++ {
		if d := at[i].Sub(at[i-1]); d < 30*time.Millisecond {
			t.Fatalf("requests %d and %d went out %s apart, the gap is 40ms (%v)", i-1, i, d, order)
		}
	}
}

func TestASoonRequestThatGivesUpDoesNotHoldTheOthersBack(t *testing.T) {
	shortPace(t, 30*time.Millisecond)
	p := newTestPacer()
	for i := 0; i < 3; i++ {
		_ = p.wait(context.Background(), "h")
	}
	ctx, cancel := context.WithCancel(Soon(context.Background()))
	cancel()
	if err := p.wait(ctx, "h"); err == nil {
		t.Fatal("a cancelled request must not be served")
	}
	p.mu.Lock()
	n := p.soon
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d soon requests are still counted as waiting", n)
	}
	start := time.Now()
	if err := p.wait(context.Background(), "h"); err != nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("the next request was held back: %v after %s", err, time.Since(start))
	}
}
