package channel

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/site"
)

func TestCheckFromErrorSaysWhatTheSiteAnswered(t *testing.T) {
	for _, c := range []struct {
		err  error
		want checkState
		ok   bool
	}{
		{internal.ErrChannelOffline, checkOffline, true},
		{internal.ErrPrivateStream, checkPrivate, true},
		{internal.ErrHiddenStream, checkPrivate, true},
		{internal.ErrAgeVerification, checkPrivate, true},
		{internal.ErrRoomPasswordRequired, checkPassword, true}, // not a private show: it needs a password
		{internal.ErrCloudflareBlocked, checkBlocked, true},
		{errors.Join(internal.ErrForbidden, internal.ErrPrivateStream), checkBlocked, true}, // a 403 matches both: it is a refusal, not a private show
		{internal.ErrNotFound, 0, false},                                                    // says nothing about being on the air
		{ioTimeout{}, 0, false},                                                             // a network hiccup keeps what was known
	} {
		if got, ok := checkFromError(c.err); ok != c.ok || (ok && got != c.want) {
			t.Errorf("%v: %v %v, want %v %v", c.err, got, ok, c.want, c.ok)
		}
	}
}

type ioTimeout struct{}

func (ioTimeout) Error() string { return "i/o timeout" }

// The LED starts blinking, follows what the lists say, and a channel that is being recorded is
// live whatever was seen last.
func TestTheLEDFollowsWhatTheListsSay(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	led := func() string { return ch.ExportInfo().Check }
	if got := led(); got != "checking" {
		t.Fatalf("a channel not looked at yet: %q", got)
	}
	steps := []struct {
		p    *site.Presence
		want string
	}{
		{nil, "offline"}, // not on the list
		{&site.Presence{Live: true}, "live"},
		{&site.Presence{Live: false}, "private"}, // on the list, but not in public
		{nil, "offline"},
	}
	for _, s := range steps {
		ch.ApplyPresence(s.p)
		if got := led(); got != s.want {
			t.Fatalf("after %+v: %q, want %q", s.p, got, s.want)
		}
	}
	ch.ApplyPresence(&site.Presence{Live: false})
	ch.UpdateOnlineStatus(true)
	if got := led(); got != "live" {
		t.Fatalf("recording: %q", got)
	}
	ch.UpdateOnlineStatus(false)
	if got := led(); got != "private" {
		t.Fatalf("back to what was seen: %q", got)
	}
	if ch.setCheck(checkPending) != true || led() != "checking" {
		t.Fatal("resuming a channel makes it blink again")
	}
}

func TestCheckedCountsOnlyTheChannelsTheSiteAnsweredAbout(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	for _, c := range []struct {
		state checkState
		rec   bool
		want  bool
	}{
		{checkPending, false, false}, {checkBlocked, false, false},
		{checkLive, false, true}, {checkOffline, false, true}, {checkPrivate, false, true},
		{checkPending, true, true}, // being recorded: it is live
	} {
		ch.stateMu.Lock()
		ch.check, ch.IsOnline = c.state, c.rec
		ch.stateMu.Unlock()
		if got := ch.Checked(); got != c.want {
			t.Errorf("%v recording=%v: %v, want %v", c.state, c.rec, got, c.want)
		}
	}
}

func TestAChannelTheSiteDoesNotKnowGetsItsOwnLED(t *testing.T) {
	api := internal.ChannelNotFound(fmt.Errorf("failed to get stream info: %w", internal.ErrNotFound))
	if c, ok := checkFromError(api); !ok || c != checkNotFound {
		t.Fatalf("a 404 of the room API: %v %v", c, ok)
	}
	if !errors.Is(api, internal.ErrNotFound) {
		t.Fatal("it must still count as a 404 for the rename check")
	}
	if _, ok := checkFromError(internal.ErrNotFound); ok {
		t.Fatal("a 404 of a playlist or a segment says nothing about the channel")
	}
	if checkNotFound.String() != "notfound" {
		t.Fatal(checkNotFound.String())
	}

	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	ch.setCheck(checkNotFound)
	ch.stateMu.RLock()
	name, checked := ch.checkNameLocked(), ch.check != checkPending
	ch.stateMu.RUnlock()
	if name != "notfound" || !checked || !ch.Checked() {
		t.Fatalf("LED %q, checked %v", name, ch.Checked())
	}
	if d := notFoundDelay(time.Minute); d != 5*time.Minute {
		t.Fatalf("a missing channel is looked for every %v, want 5 min", d)
	}
	if d := notFoundDelay(30 * time.Minute); d != 30*time.Minute {
		t.Fatalf("%v", d)
	}
}

// A paused channel the site does not know is probed much less often than the others, so that it
// does not take the place of the channels that are really there in every round.
func TestAMissingPausedChannelComesUpLessOftenForProbing(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	ch.Config.IsPaused = true
	before := time.Now().Add(-time.Minute).UnixNano()
	ch.lastProbe.Store(before)
	if ok, last := ch.ProbeCandidate(); !ok || last != before {
		t.Fatalf("a normal paused channel: %v %d", ok, last)
	}
	ch.setCheck(checkNotFound)
	if ok, last := ch.ProbeCandidate(); !ok || last != before+int64(notFoundProbeExtra) {
		t.Fatalf("a missing one is pushed forward: %v %d", ok, last-before)
	}
	ch.lastProbe.Store(0)
	if _, last := ch.ProbeCandidate(); last != 0 {
		t.Fatal("never probed stays first in line")
	}
}

// The card says why the site does not know a channel when the site's own words say so.
func TestTheCardSaysWhyTheSiteDoesNotKnowTheChannel(t *testing.T) {
	for note, want := range map[string]string{
		"This room has been banned.":   "banned",
		"Room is deleted":              "deleted",
		"":                             "",
		"Not available to your region": "",
	} {
		if got := checkBadge(note); got != want {
			t.Errorf("checkBadge(%q) = %q, want %q", note, got, want)
		}
	}
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	ch.setCheckNote("This room has been banned.")
	ch.setCheck(checkNotFound)
	if i := ch.ExportInfo(); i.Check != "notfound" || i.CheckBadge != "banned" || i.CheckNote != "This room has been banned." {
		t.Fatalf("export: %q %q %q", i.Check, i.CheckBadge, i.CheckNote)
	}
	ch.setCheck(checkOffline) // the site knows the channel again: the old words go away
	if i := ch.ExportInfo(); i.CheckNote != "" || i.CheckBadge != "" {
		t.Fatalf("the note outlived the answer: %q %q", i.CheckNote, i.CheckBadge)
	}
}
