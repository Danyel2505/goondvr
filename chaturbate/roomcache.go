package chaturbate

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

// The room API of a channel is asked for by two callers: the availability probe of a paused
// channel and the stream fetch of a channel that records. When a probe finds a channel on the
// air, auto-record starts it and its first fetch asks the same address again a moment later; and
// two callers may ask at the same instant. They share one request. The answer is kept for a few
// seconds only when the channel is on the air, and only for the stream fetch (what a recording
// starts from). A probe always wants a fresh answer, so it never reads a finished one (it does
// join a request that is on its way), and an "offline" answer is never kept: a channel resumed
// right after one must be looked at again, not told the same thing for an interval.
//
// (A variable only so that tests can shorten it.)
var roomTTL = 10 * time.Second

type roomAnswer struct {
	done chan struct{} // closed when body and err are set
	body string
	err  error
	at   time.Time
	live bool
}

var rooms struct {
	mu sync.Mutex
	m  map[string]*roomAnswer
}

// fetchRoom is req.Get(apiURL), with the sharing described above (fresh: do not reuse a finished answer).
func fetchRoom(ctx context.Context, req *internal.Req, apiURL string, fresh bool) (string, error) {
	key := apiURL + "|" + internal.VariantName(ctx) // an answer got one way is not shared with another (see internal.FindVariant)
	for {
		rooms.mu.Lock()
		if rooms.m == nil {
			rooms.m = map[string]*roomAnswer{}
		}
		a := rooms.m[key]
		if a != nil {
			select {
			case <-a.done:
				if fresh || !a.live || time.Since(a.at) >= roomTTL {
					a = nil // finished and no longer worth sharing
				}
			default: // still on its way: wait for it
			}
		}
		if a == nil {
			a = &roomAnswer{done: make(chan struct{})}
			rooms.m[key] = a
			if len(rooms.m) > 1024 {
				for k, v := range rooms.m {
					select {
					case <-v.done:
						if !v.live || time.Since(v.at) >= roomTTL {
							delete(rooms.m, k)
						}
					default:
					}
				}
			}
			rooms.mu.Unlock()
			a.body, a.err = req.Get(ctx, apiURL)
			a.at = time.Now()
			if a.err == nil {
				var r struct {
					HLSSource string `json:"hls_source"`
				}
				a.live = json.Unmarshal([]byte(a.body), &r) == nil && r.HLSSource != ""
			}
			close(a.done)
			return a.body, a.err
		}
		rooms.mu.Unlock()

		select {
		case <-a.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		// The caller that made the request may have been cancelled (a pause): that says nothing
		// about this one, which asks again.
		if a.err != nil && (errors.Is(a.err, context.Canceled) || errors.Is(a.err, context.DeadlineExceeded) || errors.Is(a.err, internal.ErrBusy)) && ctx.Err() == nil {
			continue
		}
		return a.body, a.err
	}
}
