package channel

import (
	"errors"
	"strings"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

// What the last look at the channel found. The card shows it as a LED: checkPending is the
// blinking one (the channel has not been looked at yet since it started or resumed), the
// others say that the site answered and what it said.
type checkState uint8

const (
	checkPending  checkState = iota // not looked at yet
	checkLive                       // broadcasting in public
	checkOffline                    // not broadcasting
	checkPrivate                    // in a private or hidden show, or behind an age check
	checkBlocked                    // Cloudflare answered instead of the site, or the site refused the request (403); it tries again by itself
	checkNotFound                   // the site has no such channel: deleted, banned or renamed
	checkPassword                   // the room needs a password: it cannot be recorded, and that rarely changes
)

func (c checkState) String() string {
	switch c {
	case checkLive:
		return "live"
	case checkOffline:
		return "offline"
	case checkPrivate:
		return "private"
	case checkBlocked:
		return "blocked"
	case checkNotFound:
		return "notfound"
	case checkPassword:
		return "password"
	}
	return "checking"
}

// setCheckLocked stores what the last look found and reports whether that changed it. It
// does not publish anything. Callers hold stateMu.
func (ch *Channel) setCheckLocked(c checkState) bool {
	if c != checkNotFound {
		ch.checkNote = "" // the site's words belong to a "not found" answer only
	}
	if ch.check == c {
		return false
	}
	was := ch.check
	ch.check = c
	if was != checkPending { // the first look after the program starts only finds out; it is not news
		ch.noteCheckLocked(c)
	}
	return true
}

// noteCheckLocked puts in the event list what the look at the channel found, when it is worth a line.
func (ch *Channel) noteCheckLocked(c checkState) {
	site, user := ch.Config.Site, ch.Config.Username
	switch c {
	case checkPrivate:
		internal.NoteEvery(10*time.Minute, "private", site, user, "")
	case checkPassword:
		internal.Note("password", site, user, "")
	case checkBlocked:
		internal.NoteEvery(10*time.Minute, "blocked", site, user, "")
	case checkNotFound:
		kind := checkBadge(ch.checkNote)
		if kind == "" {
			kind = "notfound"
		}
		internal.Note(kind, site, user, "")
	}
}

// setCheckNote keeps what the site said with a "not found" answer ("This room has been banned."), for
// the card; call it before setCheck(checkNotFound).
func (ch *Channel) setCheckNote(note string) {
	ch.stateMu.Lock()
	ch.checkNote = note
	ch.stateMu.Unlock()
}

// checkBadge names why the site does not know the channel, when its own words say so ("" = unknown).
func checkBadge(note string) string {
	n := strings.ToLower(note)
	switch {
	case strings.Contains(n, "banned"):
		return "banned"
	case strings.Contains(n, "deleted"):
		return "deleted"
	}
	return ""
}

func (ch *Channel) setCheck(c checkState) bool {
	ch.stateMu.Lock()
	defer ch.stateMu.Unlock()
	return ch.setCheckLocked(c)
}

// checkName is the state shown by the LED of the card: a channel that is being recorded is
// live whatever the last look said. Callers hold stateMu.
func (ch *Channel) checkNameLocked() string {
	if ch.IsOnline {
		return checkLive.String()
	}
	return ch.check.String()
}

// checkFromError maps what the site answered to a look at the channel; ok is false for the
// errors that say nothing about the channel (network hiccups, cancellation).
func checkFromError(err error) (c checkState, ok bool) {
	switch {
	case errors.Is(err, internal.ErrChannelOffline):
		return checkOffline, true
	case errors.Is(err, internal.ErrForbidden), errors.Is(err, internal.ErrCloudflareBlocked):
		return checkBlocked, true // refused: it says nothing about the channel (it matches ErrPrivateStream too, so it comes first)
	case errors.Is(err, internal.ErrRoomPasswordRequired):
		return checkPassword, true
	case errors.Is(err, internal.ErrPrivateStream), errors.Is(err, internal.ErrHiddenStream),
		errors.Is(err, internal.ErrAgeVerification):
		return checkPrivate, true
	case errors.Is(err, internal.ErrChannelNotFound):
		return checkNotFound, true
	}
	return 0, false
}

// Checked reports whether the site has answered about the channel since it started or
// resumed: the LED is on a final colour (live, offline or private), not blinking or blocked.
func (ch *Channel) Checked() bool {
	ch.stateMu.RLock()
	defer ch.stateMu.RUnlock()
	return ch.IsOnline || (ch.check != checkPending && ch.check != checkBlocked)
}
