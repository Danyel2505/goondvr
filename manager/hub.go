package manager

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/router/view"
)

// A small Server-Sent Events hub for the dashboard.
//
// It replaces github.com/r3labs/sse, which has two properties that froze the
// web UI of busy installations:
//
//   - its stream loop sends to every browser with a blocking send, so ONE tab
//     that stops reading (frozen, throttled, network stalled) blocks the loop
//     and no other tab receives anything any more;
//   - an event without data ends the response of every connected browser, which
//     is what the 30 s "heartbeat" used to do (events published while the
//     browser was reconnecting were lost).
//
// Here every browser has its own queue. Publishing never blocks: a browser
// whose queue overflows is disconnected (it reconnects by itself, see below)
// and nobody else is affected.
//
// Every event is a complete snapshot of one card, so nothing is lost by
// dropping a slow browser as long as it receives the current state when it
// comes back: a connection that arrives with a Last-Event-ID header (automatic
// EventSource reconnect) or ?resync=1 (the page's own reconnect) is sent the
// state of every channel first. The very first connection of a page does not
// need that, the page was just rendered.

const (
	hubMinQueue      = 512              // events a browser may be behind before it is dropped
	hubWriteTimeout  = 15 * time.Second // a single write to a browser may take this long
	hubRetryMillis   = 2000             // EventSource reconnect delay announced to browsers
	hubKeepAliveText = "keep-alive"
)

// heartbeatInterval is how often a comment is sent to every browser so that
// proxies keep the connection open and a dead connection is noticed.
// (A variable only so tests can shorten it.)
var heartbeatInterval = 15 * time.Second

// viewSet is a set of variants (language and layout, see view.Variant).
type viewSet [view.NumVariants]bool

func (v viewSet) any() bool {
	for _, on := range v {
		if on {
			return true
		}
	}
	return false
}

// hubMessage is one named event, as sent to browsers.
//
// A card is drawn in several variants (language and layout) but a browser shows one, so a card event
// carries the markup of each wanted layout in byView (has says which were
// rendered) and every browser gets only its own. Other events use data.
type hubMessage struct {
	event  string
	data   []byte
	byView [view.NumVariants][]byte
	has    viewSet
}

// forView is the plain message one browser receives.
func (m hubMessage) forView(v int) hubMessage {
	if m.has.any() {
		m.data = m.byView[v]
		m.has = viewSet{}
	}
	return m
}

type hubSub struct {
	ch      chan []byte   // wire frames waiting to be written
	dropped chan struct{} // closed when the subscriber was removed for being too slow
	view    int           // variant (language and layout) this browser shows
}

type hub struct {
	mu     sync.Mutex
	subs   map[*hubSub]struct{}
	lastID uint64
}

func newHub() *hub {
	return &hub{subs: make(map[*hubSub]struct{})}
}

// frame renders one event in the text/event-stream format.
func frame(id uint64, m hubMessage) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "id: %d\n", id)
	if m.event != "" {
		name := strings.NewReplacer("\r", "", "\n", "").Replace(m.event)
		fmt.Fprintf(&b, "event: %s\n", name)
	}
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(m.data))
	for _, line := range strings.Split(text, "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}

// publish sends an event to every connected browser. It never blocks.
func (h *hub) publish(m hubMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.lastID++
	var frames [view.NumVariants][]byte // one per variant, built when a browser needs it
	for sub := range h.subs {
		v := 0
		if m.has.any() {
			if !m.has[sub.view] {
				continue // rendered when nobody showed this layout: it gets the next update
			}
			v = sub.view
		}
		if frames[v] == nil {
			frames[v] = frame(h.lastID, m.forView(v))
		}
		select {
		case sub.ch <- frames[v]:
		default:
			h.dropLocked(sub) // too slow: it will reconnect and get a fresh snapshot
		}
	}
}

// views returns the layouts that at least one connected browser shows.
func (h *hub) views() (v viewSet) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		v[sub.view] = true
	}
	return v
}

// comment sends an SSE comment line (ignored by EventSource) to every browser.
func (h *hub) comment(text string) {
	f := []byte(": " + text + "\n\n")

	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		select {
		case sub.ch <- f:
		default:
			h.dropLocked(sub)
		}
	}
}

func (h *hub) dropLocked(sub *hubSub) {
	if _, ok := h.subs[sub]; ok {
		delete(h.subs, sub)
		close(sub.dropped)
	}
}

// subscribe registers a browser that shows layout number view. The snapshot (may
// be nil) is queued before any live event, atomically with the registration, so
// the browser sees the state first and every later change after it.
func (h *hub) subscribe(snapshot []hubMessage, view int) (*hubSub, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()

	size := hubMinQueue
	if n := 2*len(snapshot) + hubMinQueue/2; n > size {
		size = n // a big dashboard must fit its own snapshot
	}
	sub := &hubSub{ch: make(chan []byte, size), dropped: make(chan struct{}), view: view}
	for _, m := range snapshot {
		sub.ch <- frame(h.lastID, m)
	}
	h.subs[sub] = struct{}{}
	return sub, h.lastID
}

func (h *hub) unsubscribe(sub *hubSub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(sub)
}

// count returns the number of connected browsers.
func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// serve handles one browser connection until it goes away or is dropped.
// snapshot is called only for reconnections (see the comment at the top); it
// renders the cards in the layout the browser asked for with ?view=.
func (h *hub) serve(w http.ResponseWriter, r *http.Request, snapshot func(view int) []hubMessage) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-cache")
	hd.Set("Connection", "keep-alive")
	hd.Set("X-Accel-Buffering", "no")

	q := r.URL.Query()
	view := view.Variant(q.Get("lang"), q.Get("view"))
	var snap []hubMessage
	if snapshot != nil && (r.Header.Get("Last-Event-ID") != "" || r.URL.Query().Get("resync") == "1") {
		snap = snapshot(view)
	}
	sub, id := h.subscribe(snap, view)
	defer h.unsubscribe(sub)
	// What happens to each browser goes to the log file: when the page "freezes" and comes back, this says
	// whether the connection was lost, dropped for being slow or never stopped.
	opened, why := time.Now(), "the browser went away"
	internal.Diag("SSE browser connected (%d connected, resync=%v)", h.count(), snap != nil)
	defer func() {
		internal.Diag("SSE browser gone after %s: %s (%d connected)", time.Since(opened).Round(time.Second), why, h.count()-1)
	}()

	rc := http.NewResponseController(w)
	write := func(b []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(hubWriteTimeout)) // not supported: no deadline, still correct
		_, err := w.Write(b)
		return err
	}

	// Announce the reconnect delay and the current event id (so that even a
	// browser that never receives an event reconnects with a Last-Event-ID).
	w.WriteHeader(http.StatusOK)
	if err := write([]byte(fmt.Sprintf("retry: %d\nid: %d\n\n", hubRetryMillis, id))); err != nil {
		why = "the first write failed"
		return
	}
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.dropped:
			why = "dropped for being too slow (it reconnects by itself)"
			return
		case b := <-sub.ch:
			if write(b) != nil {
				why = "a write failed or timed out (the browser stopped reading)"
				return
			}
			// Write everything that is already waiting, then flush once.
		drain:
			for {
				select {
				case b = <-sub.ch:
					if write(b) != nil {
						why = "a write failed or timed out (the browser stopped reading)"
						return
					}
				default:
					break drain
				}
			}
			flusher.Flush()
		}
	}
}
