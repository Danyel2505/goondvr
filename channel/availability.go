package channel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/site"
)

// A channel that is paused is not looked at by Monitor, so nothing tells the UI
// that it is on air. The manager's presence engine (manager/presence.go) finds
// out in the background, whether or not a browser is open: mainly from the
// list of rooms on the air (ApplyPresence), and, when that fails, by asking the
// site about each paused channel (ProbeAvailability). The answer is kept in
// Channel.Available. Channels that are being monitored do not need this:
// Monitor sets Available itself (recording => true, the site says
// offline/private/hidden => false).

// setAvailable stores whether the channel is on air and reports whether that
// changed. It does not publish anything.
func (ch *Channel) setAvailable(v bool) bool {
	ch.stateMu.Lock()
	defer ch.stateMu.Unlock()
	if ch.Available == v {
		return false
	}
	ch.Available = v
	ch.markSeenLocked() // on air now, or it just went off the air
	if !v && !ch.IsOnline {
		ch.NumViewers = 0
	}
	return true
}

// IsAvailable reports whether the channel is broadcasting right now.
func (ch *Channel) IsAvailable() bool {
	ch.stateMu.RLock()
	defer ch.stateMu.RUnlock()
	return ch.Available || ch.IsOnline
}

// notFoundProbeExtra is how much longer a channel the site does not know waits for its next
// probe: a deleted account rarely comes back, and asking for it every round only takes the place
// of the channels that are really there (a renamed one is found by the rename check instead).
const notFoundProbeExtra = 4 * time.Minute

// passwordProbeExtra is the same for a room that needs a password: it hardly ever changes, and the
// probe only takes the place of channels that may be on the air.
const passwordProbeExtra = 8 * time.Minute

// ProbeCandidate reports whether the channel should be probed (it is paused and
// not recording) and when it was probed last (unix nanoseconds, 0 = never). For a channel the
// site does not know that moment is pushed forward, so that it comes up less often.
func (ch *Channel) ProbeCandidate() (eligible bool, last int64) {
	if !ch.Paused() || ch.Online() {
		return false, 0
	}
	last = ch.lastProbe.Load()
	ch.stateMu.RLock()
	unknown, locked := ch.check == checkNotFound, ch.check == checkPassword
	ch.stateMu.RUnlock()
	if unknown && last != 0 {
		last += int64(notFoundProbeExtra)
	}
	if locked && last != 0 {
		last += int64(passwordProbeExtra)
	}
	return true, last
}

// LastLiveUnix is the last moment the channel was seen on the air (0 = never): when the presence
// engine has to choose whom to ask about first, the ones seen recently go before the rest.
func (ch *Channel) LastLiveUnix() int64 {
	ch.stateMu.RLock()
	defer ch.stateMu.RUnlock()
	return max(ch.LastSeen, ch.StreamedAt)
}

// ProbeAvailability asks the site once whether the channel is broadcasting and
// updates the card if the answer changed. A failed probe leaves the previous
// answer alone and is returned so that the caller can back off.
func (ch *Channel) ProbeAvailability(ctx context.Context, req *internal.Req) error {
	ch.lastProbe.Store(time.Now().UnixNano())
	src, ok := resolveSite(ch.Config.Site).(site.AvailabilitySource)
	if !ok {
		return fmt.Errorf("site %q cannot report availability", ch.Config.Site)
	}
	av, err := src.FetchAvailability(ctx, req, ch.Config.Username)
	if err != nil {
		if errors.Is(err, internal.ErrNotFound) {
			ch.NoteNotFound()
		}
		if errors.Is(err, internal.ErrChannelNotFound) && ch.Paused() && !ch.Online() {
			ch.setCheckNote(internal.Detail(err))
		}
		if errors.Is(err, internal.ErrChannelNotFound) && ch.Paused() && !ch.Online() && ch.setCheck(checkNotFound) {
			ch.UpdateNow() // the LED
		}
		return err
	}
	ch.noteRoomMeta(av.RoomTitle, av.Gender, av.SummaryCardImage) // the same answer, nothing more to ask
	if ch.Online() || !ch.Paused() {
		return nil // it was resumed meanwhile: Monitor owns the state from now on
	}

	ch.stateMu.Lock()
	changed := ch.Available != av.Live
	ch.Available = av.Live
	look := checkOffline
	switch {
	case av.Live:
		look = checkLive
	case av.Status == "password":
		look = checkPassword
	case av.Status == "private", av.Status == "hidden":
		look = checkPrivate
	}
	checkChanged := ch.setCheckLocked(look)
	if changed {
		ch.markSeenLocked()
	}
	if av.Live {
		if av.NumViewers > 0 {
			ch.NumViewers = av.NumViewers
		}
		if av.LiveThumbURL != "" {
			ch.LiveThumbURL = av.LiveThumbURL // read per request by the preview proxy: no redraw needed
		}
	} else {
		ch.NumViewers = 0
	}
	ch.stateMu.Unlock()

	if changed {
		ch.noteAir(av.Live)
		ch.UpdateThumb() // the card switches between the profile photo and the live preview
		ch.UpdateNow()
	} else if checkChanged {
		ch.UpdateNow() // the LED
	}
	return nil
}

// ApplyPresence records what a list of rooms on the air says about the channel
// (p == nil: the channel is not on the list, i.e. it is off the air). It is the
// main way the "on air" mark is kept up to date (see manager/presence.go).
// Tags are kept for every channel; the "on air" mark only for the ones that
// are not being recorded (Monitor owns the state of those). It returns whether
// the mark and the tags changed. A failed list never gets here.
func (ch *Channel) ApplyPresence(p *site.Presence) (airChanged, tagsChanged bool) {
	live := p != nil && p.Live
	ch.stateMu.Lock()
	if p != nil && len(p.Tags) > 0 && !sameTags(ch.Config.Tags, p.Tags) {
		ch.Config.Tags = p.Tags
		tagsChanged = true
	}
	if ch.IsOnline {
		ch.stateMu.Unlock()
		return false, tagsChanged
	}
	airChanged = ch.Available != live
	ch.Available = live
	look := checkOffline // not on the list
	if live {
		look = checkLive
	} else if p != nil {
		look = checkPrivate // on the list, but not in public: private, group or hidden show, or away
	} else if ch.check == checkNotFound {
		look = checkNotFound // not being on the list says nothing about whether the channel exists
	}
	checkChanged := ch.setCheckLocked(look)
	if airChanged {
		ch.markSeenLocked()
	}
	if live {
		if p.NumViewers > 0 {
			ch.NumViewers = p.NumViewers
		}
	} else {
		ch.NumViewers = 0
	}
	ch.stateMu.Unlock()
	ch.lastProbe.Store(time.Now().UnixNano())
	if airChanged || checkChanged {
		show, viewers := "", 0
		if p != nil {
			show, viewers = p.Show, p.NumViewers
		}
		internal.Diag("PRESENCE %s: on the air=%v, listed=%v, show=%q, viewers=%d", ch.Config.Username, live, p != nil, show, viewers)
	}

	if airChanged {
		ch.noteAir(live)
		ch.UpdateThumb() // the card switches between the profile photo and the live preview
		ch.UpdateNow()
	} else if checkChanged {
		ch.UpdateNow() // the LED
	} else if tagsChanged {
		ch.Update()
	}
	return airChanged, tagsChanged
}

// OnAir reports the "on air" mark alone, whether the channel is being
// recorded or not.
func (ch *Channel) OnAir() bool { return ch.IsAvailable() }

func sameTags(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
