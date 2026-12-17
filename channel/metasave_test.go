package channel

import (
	"testing"
	"time"
)

// A new title or picture is kept in memory at once but does not rewrite the whole channel list
// every time: with hundreds of channels that was ~200 KB per change.
func TestChangesOfTitleAndPictureDoNotRewriteTheListEveryTime(t *testing.T) {
	old := metaSaveEvery
	metaSaveEvery = time.Hour
	metaSavedAt.Store(0)
	t.Cleanup(func() { metaSaveEvery = old; metaSavedAt.Store(0) })

	ui := &fakeUI{pushes: map[string]int{}}
	ch := newTestChannel(t, ui, time.Millisecond)

	ch.noteRoomMeta("first #a", "f", "https://img/1.jpg")
	ch.noteRoomMeta("second #b", "", "https://img/2.jpg")
	ch.noteRoomMeta("third #c", "", "")
	if ui.saved != 1 {
		t.Fatalf("three changes in a row saved %d times, want 1", ui.saved)
	}
	if ch.RoomTitle != "third #c" || ch.Config.RoomTitle != "third #c" || ch.Config.SummaryCardImage != "https://img/2.jpg" {
		t.Fatalf("the values must be kept in memory: %q / %q / %q", ch.RoomTitle, ch.Config.RoomTitle, ch.Config.SummaryCardImage)
	}

	ch.noteRoomMeta("third #c", "f", "https://img/2.jpg") // nothing changed
	if ui.saved != 1 {
		t.Fatalf("an unchanged answer must not save, saved %d", ui.saved)
	}

	metaSavedAt.Store(time.Now().Add(-2 * time.Hour).UnixNano())
	ch.noteRoomMeta("fourth #d", "", "")
	if ui.saved != 2 {
		t.Fatalf("after the wait a change must save again, saved %d", ui.saved)
	}
}
