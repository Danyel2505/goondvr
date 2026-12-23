package channel

import (
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

// eventsOf returns the kinds (and arguments) the channel put in the event list after mark.
func eventsOf(ch *Channel, mark uint64) (kinds []string) {
	list, _ := internal.EventsSince(mark)
	for _, e := range list {
		if e.User == ch.Config.Username {
			kinds = append(kinds, e.Kind+":"+e.Arg)
		}
	}
	return kinds
}

func sameKinds(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestRecordingStartAndEndAreInTheEventList(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	_, mark := internal.EventsSince(0)
	ch.UpdateOnlineStatus(true)
	ch.UpdateOnlineStatus(true) // already recording: nothing new
	ch.UpdateOnlineStatus(false)
	got := eventsOf(ch, mark)
	if len(got) != 2 || got[0] != "rec:" || len(got[1]) < len("recend:0s") || got[1][:7] != "recend:" {
		t.Fatalf("events = %v", got)
	}
}

func TestOnlyANewFindingOfTheLookIsAnEvent(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	_, mark := internal.EventsSince(0)
	ch.setCheck(checkPrivate) // the first look since the program started: it only finds out
	ch.setCheck(checkOffline)
	ch.setCheck(checkPrivate) // private again soon after the first one went by: said once
	ch.setCheckNote("This room has been banned.")
	ch.setCheck(checkNotFound)
	ch.setCheck(checkPassword)
	want := []string{"private:", "banned:", "password:"}
	if got := eventsOf(ch, mark); !sameKinds(got, want) && !sameKinds(got, want[1:]) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestLongRecordingsAreAnnouncedOncePerMilestone(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	ch.UpdateOnlineStatus(true)
	_, mark := internal.EventsSince(0)
	ch.NoteLongRecording() // just started: nothing
	set := func(ago time.Duration) {
		ch.stateMu.Lock()
		ch.onlineSince = time.Now().Add(-ago)
		ch.stateMu.Unlock()
	}
	set(2*time.Hour + 10*time.Minute)
	ch.NoteLongRecording() // one and two hours were reached: one line, the last
	ch.NoteLongRecording() // nothing new
	set(3*time.Hour + 5*time.Minute)
	ch.NoteLongRecording()
	if got, want := eventsOf(ch, mark), []string{"hours:2", "hours:3"}; !sameKinds(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	ch.UpdateOnlineStatus(false)
	ch.UpdateOnlineStatus(true) // a new run starts from zero
	ch.NoteLongRecording()
	if got := eventsOf(ch, mark); len(got) != 4 || got[3] != "rec:" { // hours:2, hours:3, recend, rec: and no "hours" for the new run
		t.Fatalf("events after a new run = %v", got)
	}
}
