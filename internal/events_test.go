package internal

import (
	"fmt"
	"testing"
	"time"
)

func TestTheEventListGivesOnlyWhatIsNew(t *testing.T) {
	resetEvents()
	Note("live", "chaturbate", "a", "")
	Note("rec", "chaturbate", "a", "")
	all, last := EventsSince(0)
	if len(all) != 2 || last != 2 || all[0].Kind != "live" || all[1].Seq != 2 {
		t.Fatalf("all = %+v last = %d", all, last)
	}
	Note("pause", "chaturbate", "b", "")
	more, last := EventsSince(2)
	if len(more) != 1 || more[0].Kind != "pause" || last != 3 {
		t.Fatalf("more = %+v last = %d", more, last)
	}
	none, last := EventsSince(3)
	if len(none) != 0 || last != 3 {
		t.Fatalf("none = %+v last = %d", none, last)
	}
}

func TestTheEventListKeepsTheLastOnes(t *testing.T) {
	resetEvents()
	for i := 0; i < eventsKept+50; i++ {
		Note("live", "s", fmt.Sprint("u", i), "")
	}
	all, last := EventsSince(0)
	if len(all) != eventsKept || last != eventsKept+50 || all[0].Seq != 51 {
		t.Fatalf("kept %d, last %d, first %d", len(all), last, all[0].Seq)
	}
}

func TestAChannelThatRepeatsAnEventIsNotListedEveryTime(t *testing.T) {
	resetEvents()
	NoteEvery(time.Hour, "private", "s", "a", "")
	NoteEvery(time.Hour, "private", "s", "a", "") // same channel, same kind: left out
	NoteEvery(time.Hour, "private", "s", "b", "") // another channel
	NoteEvery(time.Hour, "blocked", "s", "a", "") // another kind
	if all, _ := EventsSince(0); len(all) != 3 {
		t.Fatalf("%d events, want 3: %+v", len(all), all)
	}
}
