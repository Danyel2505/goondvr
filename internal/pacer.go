package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HeapOfChaos/goondvr/persist"
)

// Page requests to one site are spaced out: with hundreds of channels, asking in the same
// second (at start, and again every interval, as the channels stay in step) is what gets a
// site to answer with a Cloudflare block. The gap starts small and doubles when a block comes
// back (at most once per paceStep, so a burst of blocks counts once). It then shrinks again,
// but never below a floor a little above the gap that was blocked, so it settles at the pace
// the site puts up with instead of trying the blocked one again every few seconds; the floor
// then falls by a tenth for every paceForget without a block, to find out slowly whether the
// site has relaxed. Each time a floor that has fallen is blocked again, that wait doubles (up to
// paceForgetMax): a site that keeps blocking the same pace is not asked about it every half hour. The starting gap is cautious (4 requests a second at most) because the
// first block is the one that costs: a channel waits for its retry and the site gets stricter.
// A request that is urgent (a channel that has just been added, the lists of the presence
// engine) does not wait in the line, but it still takes a slot. One that is "soon" (the look at a
// channel that is on the air, to start or to resume its recording: every second of waiting is
// video that is lost) goes before the ones already waiting, but it keeps the gap after the last
// request that went out, so the pace to the site does not change. One that is optional (the
// look at a channel nobody asked to record) is not made at all while the line is long, so
// that it never delays the ones that are.
//
// (Variables only so that tests can shorten them.)
var (
	paceBase      = 250 * time.Millisecond // normal gap between two page requests to the same host
	paceMax       = 4 * time.Second
	paceRelaxMin  = 3600 * time.Millisecond // after a floor that high, the floor never falls below this (2 s, 30 a minute, and 3 s, 20 a minute, were blocked; 3.6 s and 4 s ran for hours without a block)
	paceAsleep    = 15 * time.Minute        // a pause longer than this with no request at all is the computer asleep, not a quiet site
	paceStep      = 5 * time.Second         // the gap doubles at most this often
	paceEase      = 30 * time.Second        // and shrinks by a fifth after this long without a block
	paceForget    = 10 * time.Minute        // the floor falls by a tenth after this long without a block
	paceForgetMax = 4 * time.Hour           // ... which becomes this long at most, after floors that fell were blocked again
	paceLog       = time.Minute             // the log tells about blocks at most this often
	paceSoonPoll  = 10 * time.Millisecond   // how often a request that let a soon one go first looks again
	paceLowLine   = 4                       // optional requests are refused when this many requests (gaps) are already waiting
)

// ErrBusy is what an optional request (see Low) gets when the line to the site is long.
var ErrBusy = errors.New("the line to the site is long: optional request not made")

type urgentKey struct{}
type pacedKey struct{}

// Urgent marks the requests made with ctx as not worth waiting in line for.
func Urgent(ctx context.Context) context.Context { return context.WithValue(ctx, urgentKey{}, true) }

// UrgentFor is Urgent for the first n page requests made with ctx (the first look at a channel
// that has just been added), after which they wait in line like the others.
func UrgentFor(ctx context.Context, n int32) context.Context {
	left := new(atomic.Int32)
	left.Store(n)
	return context.WithValue(ctx, urgentKey{}, left)
}

type soonKey struct{}

// Soon marks the requests made with ctx as the ones to serve before the others in line (see above).
func Soon(ctx context.Context) context.Context { return context.WithValue(ctx, soonKey{}, true) }

// IsSoon reports whether ctx was marked with Soon.
func IsSoon(ctx context.Context) bool { return ctx.Value(soonKey{}) != nil }

type lowKey struct{}

// Low marks the requests made with ctx as optional: while more than paceLowLine requests are
// already waiting for their turn they are not made (ErrBusy) instead of making the line longer.
func Low(ctx context.Context) context.Context { return context.WithValue(ctx, lowKey{}, true) }

func isLow(ctx context.Context) bool { return ctx.Value(lowKey{}) != nil }

func isUrgent(ctx context.Context) bool {
	switch v := ctx.Value(urgentKey{}).(type) {
	case bool:
		return v
	case *atomic.Int32:
		return v.Add(-1) >= 0
	}
	return false
}

// PaceFile is where the pace learned from the blocks is kept between runs, so that a restart
// does not have to be blocked again to find it out ("" = nowhere).
var PaceFile string

type savedPace struct {
	FloorMs int64 `json:"floor_ms"`
	At      int64 `json:"at"` // unix seconds of the block that set it
}

var (
	savedMu sync.Mutex
	saved   map[string]savedPace // host -> pace; read from PaceFile the first time it is needed
)

func loadSavedLocked() {
	if saved != nil {
		return
	}
	if b, err := os.ReadFile(PaceFile); err == nil && PaceFile != "" {
		_ = json.Unmarshal(b, &saved)
	}
	if saved == nil {
		saved = map[string]savedPace{}
	}
}

func remember(host string, floor time.Duration, at time.Time) {
	savedMu.Lock()
	defer savedMu.Unlock()
	if PaceFile == "" { // read under the lock: a test changes it while an earlier block is still being saved
		return
	}
	loadSavedLocked()
	saved[host] = savedPace{FloorMs: floor.Milliseconds(), At: at.Unix()}
	b, err := json.Marshal(saved)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(PaceFile), 0o755) == nil {
		_ = persist.WriteFile(PaceFile, b, 0o644)
	}
}

type pacer struct {
	mu        sync.Mutex
	next      time.Time // when the next request in line may start
	last      time.Time // when the last request went out
	gap       time.Duration
	floor     time.Duration // the gap does not shrink below this while the last block is recent
	peak      time.Duration // the highest floor there has been
	forget    time.Duration // how long without a block before the floor falls a tenth (0 = paceForget)
	soon      int           // requests that are soon waiting for their turn: the others let them go first
	floorAt   time.Time     // since when the floor stands (it falls by a tenth every paceForget)
	lastBlock time.Time     // last time a block came back
	lastStep  time.Time     // last time the gap changed
	lastLog   time.Time
	starts    [1024]int64 // when the last requests really started (unix nanos, a ring), for the log
	nstarts   int
}

// startedLocked records that a request is going out now.
func (p *pacer) startedLocked(now time.Time) {
	p.starts[p.nstarts%len(p.starts)] = now.UnixNano()
	p.nstarts++
}

// sinceLocked counts the requests that went out in the last d.
func (p *pacer) sinceLocked(now time.Time, d time.Duration) int {
	n, from := 0, now.Add(-d).UnixNano()
	for _, t := range p.starts {
		if t >= from {
			n++
		}
	}
	return n
}

var pacers sync.Map // host -> *pacer

func hostOf(raw string) string {
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	if i := strings.IndexAny(raw, "/?#"); i >= 0 {
		raw = raw[:i]
	}
	return strings.ToLower(raw)
}

func pacerFor(host string) *pacer {
	if p, ok := pacers.Load(host); ok {
		return p.(*pacer)
	}
	n := &pacer{gap: paceBase}
	savedMu.Lock()
	loadSavedLocked()
	sp, ok := saved[host]
	savedMu.Unlock()
	if ok && sp.FloorMs > 0 { // blocked in an earlier run: start from there
		// The time the program was off does not count as time without a block: the site's limit
		// did not change meanwhile, and starting fast again cost four blocks and, because they came
		// "after the floor had fallen", a floor that then stayed for hours. From here it falls as usual.
		now := time.Now()
		n.floor = time.Duration(sp.FloorMs) * time.Millisecond
		if n.floor > paceMax {
			n.floor = paceMax
		}
		n.gap, n.floorAt, n.lastBlock, n.lastStep = n.floor, now, now, now
		n.peak = n.floor
	}
	p, _ := pacers.LoadOrStore(host, n)
	return p.(*pacer)
}

// easeLocked shrinks the gap by a fifth for every paceEase that has gone by without a block,
// down to the floor, and the floor by a tenth for every paceForget (never below paceRelaxMin once
// it has been that high).
func (p *pacer) easeLocked(now time.Time) {
	// The clock keeps running while Windows sleeps, and the site's limit does not relax meanwhile: a
	// wake-up after a night used to find the floor "forgotten", go out at a request every 250 ms and
	// be blocked four times. Only paceAsleep of such a pause counts as quiet.
	if !p.last.IsZero() {
		if skip := now.Sub(p.last) - paceAsleep; skip > 0 {
			p.floorAt, p.lastBlock, p.lastStep = p.floorAt.Add(skip), p.lastBlock.Add(skip), p.lastStep.Add(skip)
			p.last = p.last.Add(skip) // counted once
		}
	}
	hold := paceForget
	if p.forget > hold {
		hold = p.forget
	}
	lowest := paceBase
	if p.peak >= paceRelaxMin { // the site blocked a pace this slow already: it is not tried again below paceRelaxMin
		lowest = paceRelaxMin
	}
	for p.floor > lowest && now.Sub(p.floorAt) >= hold {
		p.floor = max(p.floor*9/10, lowest)
		p.floorAt = p.floorAt.Add(hold)
	}
	for p.gap > max(p.floor, paceBase) && now.Sub(p.lastBlock) >= paceEase && now.Sub(p.lastStep) >= paceEase {
		p.gap = max(p.gap*4/5, p.floor, paceBase)
		p.lastStep = p.lastStep.Add(paceEase)
	}
}

// wait blocks until it is this request's turn (or ctx ends). The turn reserved on arrival keeps
// the order of the line; on top of that no request goes out less than the current gap after the
// last one, so that when a block makes the gap longer, the requests already waiting slow down
// too instead of going out at the old pace and being blocked one after another.
func (p *pacer) wait(ctx context.Context, host string) error {
	p.mu.Lock()
	now := time.Now()
	p.easeLocked(now)
	urgent := isUrgent(ctx)
	if !urgent && isLow(ctx) && p.next.Sub(now) > time.Duration(paceLowLine)*p.gap {
		p.mu.Unlock()
		return ErrBusy
	}
	soon := !urgent && IsSoon(ctx)
	slot := p.next
	if slot.Before(now) || urgent || soon {
		slot = now
	}
	if after := slot.Add(p.gap); after.After(p.next) {
		p.next = after
	}
	if soon {
		p.soon++
	}
	p.mu.Unlock()
	leave := func() { // a soon request that gives up stops holding the others back
		if soon {
			p.mu.Lock()
			p.soon--
			p.mu.Unlock()
		}
	}

	for d := slot.Sub(now); ; {
		if d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				leave()
				return ctx.Err()
			}
		} else if err := ctx.Err(); err != nil {
			leave()
			return err
		}
		p.mu.Lock()
		now = time.Now()
		p.easeLocked(now)
		ready := p.last.Add(p.gap)
		if urgent || (!now.Before(ready) && (soon || p.soon == 0)) {
			p.last = now
			p.startedLocked(now)
			if soon {
				p.soon--
			}
			p.mu.Unlock()
			return nil
		}
		d = max(ready.Sub(now), paceSoonPoll) // the turn is free but a soon request is waiting for it: look again shortly
		p.mu.Unlock()
	}
}

// blocked tells the pacer that the site answered a page request with a Cloudflare block.
func (p *pacer) blocked(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.lastBlock = now
	p.floorAt = now
	if p.floor > 0 && p.floor < p.peak { // the floor had fallen and this pace is blocked again: do not try it so soon next time
		p.forget = max(p.forget, paceForget) * 2
		if p.forget > paceForgetMax {
			p.forget = paceForgetMax
		}
	}
	if p.gap >= paceMax || now.Sub(p.lastStep) < paceStep {
		return
	}
	// (not the builtin min: this package has its own, for ints)
	above := p.gap * 2 // clearly slower than the gap that was blocked
	if above > paceMax {
		above = paceMax
	}
	if above > p.floor {
		p.floor = above
		go remember(host, above, now)
	}
	if p.floor > p.peak {
		p.peak = p.floor
	}
	before := p.gap
	p.gap *= 2
	if p.gap > paceMax {
		p.gap = paceMax
	}
	p.lastStep = now
	if now.Sub(p.lastLog) >= paceLog {
		p.lastLog = now
		backlog := p.next.Sub(now).Round(time.Second)
		if backlog < 0 {
			backlog = 0
		}
		log.Printf("WARN  %s: Cloudflare blocked a request after %d requests in the last 10 s and %d in the last minute (%s of requests waiting); page requests slowed from one every %s to one every %s, and will not go faster than one every %s for a while",
			host, p.sinceLocked(now, 10*time.Second), p.sinceLocked(now, time.Minute), backlog, before, p.gap, p.floor)
	}
}

// PaceSummary says how the line to a host is doing, for the log file: the gap and the floor, how
// long the requests already waiting will take, and how many went out in the last minute and the
// last five.
func PaceSummary(host string) string {
	p, ok := pacers.Load(host)
	if !ok {
		return "no page requests yet"
	}
	pc := p.(*pacer)
	pc.mu.Lock()
	defer pc.mu.Unlock()
	now := time.Now()
	backlog := pc.next.Sub(now).Round(time.Second)
	if backlog < 0 {
		backlog = 0
	}
	return fmt.Sprintf("line to %s: one request every %s (floor %s, waits %s of requests), %d requests in the last minute, %d in the last 5",
		host, pc.gap, pc.floor, backlog, pc.sinceLocked(now, time.Minute), pc.sinceLocked(now, 5*time.Minute))
}

// paceWait makes a page request wait for its turn. Media requests (segments and playlists
// of a CDN) are never spaced out.
func (h *Req) paceWait(ctx context.Context, host string) error {
	if h.isMedia {
		return nil
	}
	return pacerFor(host).wait(ctx, host)
}

func (h *Req) paceBlocked(host string) {
	if !h.isMedia {
		pacerFor(host).blocked(host)
	}
}
