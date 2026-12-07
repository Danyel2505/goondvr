package internal

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Page requests to one site are spaced out: with hundreds of channels, asking in the same
// second (at start, and again every interval, as the channels stay in step) is what gets a
// site to answer with a Cloudflare block. The gap starts small, doubles when a block comes
// back (at most once per paceStep, so a burst of blocks counts once) and shrinks again by
// halves while no block is seen. A request that is urgent (a channel that has just been
// added, the lists of the presence engine) does not wait in the line, but it still takes a slot.
//
// (Variables only so that tests can shorten them.)
var (
	paceBase = 100 * time.Millisecond // normal gap between two page requests to the same host
	paceMax  = 4 * time.Second
	paceStep = 5 * time.Second  // the gap doubles at most this often
	paceEase = 20 * time.Second // and halves after this long without a block
)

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

func isUrgent(ctx context.Context) bool {
	switch v := ctx.Value(urgentKey{}).(type) {
	case bool:
		return v
	case *atomic.Int32:
		return v.Add(-1) >= 0
	}
	return false
}

type pacer struct {
	mu        sync.Mutex
	next      time.Time // when the next request in line may start
	gap       time.Duration
	lastBlock time.Time // last time a block came back
	lastStep  time.Time // last time the gap changed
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
	p, _ := pacers.LoadOrStore(host, &pacer{gap: paceBase})
	return p.(*pacer)
}

// easeLocked halves the gap for every paceEase that has gone by without a block.
func (p *pacer) easeLocked(host string, now time.Time) {
	for p.gap > paceBase && now.Sub(p.lastBlock) >= paceEase && now.Sub(p.lastStep) >= paceEase {
		p.gap = max(p.gap/2, paceBase)
		p.lastStep = p.lastStep.Add(paceEase)
		if p.gap == paceBase {
			log.Printf("INFO  %s: requests back to normal pace", host)
		}
	}
}

// wait blocks until it is this request's turn (or ctx ends).
func (p *pacer) wait(ctx context.Context, host string) error {
	p.mu.Lock()
	now := time.Now()
	p.easeLocked(host, now)
	slot := p.next
	if slot.Before(now) || isUrgent(ctx) {
		slot = now
	}
	if after := slot.Add(p.gap); after.After(p.next) {
		p.next = after
	}
	p.mu.Unlock()

	d := slot.Sub(now)
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// blocked tells the pacer that the site answered a page request with a Cloudflare block.
func (p *pacer) blocked(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.lastBlock = now
	if p.gap < paceMax && now.Sub(p.lastStep) >= paceStep {
		p.gap *= 2
		if p.gap > paceMax {
			p.gap = paceMax
		}
		p.lastStep = now
		log.Printf("WARN  %s: Cloudflare blocked a request, page requests now %s apart", host, p.gap)
	}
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
