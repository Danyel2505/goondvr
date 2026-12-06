package channel

import (
	"testing"
	"time"
)

// fileMu is held while a segment is written and while a recording is flushed and
// closed. The card of the channel (and with it the answer to the Pause button) used
// to be drawn only after that, which on a busy disk took seconds.
func TestTheCardIsDrawnWhileTheRecordingFileIsBusy(t *testing.T) {
	ui := &fakeUI{pushes: map[string]int{}}
	ch := newTestChannel(t, ui, time.Millisecond)

	ch.fileMu.Lock()
	ch.Duration, ch.Filesize, ch.TotalDiskUsageBytes = 90, 5<<20, 7<<20
	ch.fileMu.Unlock()
	before := ch.ExportInfo() // the last look at the file

	ch.fileMu.Lock() // a segment is being written, or the file is being flushed
	released := false
	release := func() {
		if !released {
			released = true
			ch.fileMu.Unlock()
		}
	}
	defer release()

	got := make(chan struct{})
	go func() {
		ch.Pause()
		ch.ExportInfo()
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(time.Second):
		release()
		<-got // it reads globals that the cleanup restores
		t.Fatal("the card waited for the recording file")
	}
	info := ch.ExportInfo()
	if !info.IsPaused {
		t.Fatal("the card must show the new state (paused) at once")
	}
	if info.Duration != before.Duration || info.Filesize != before.Filesize || info.TotalDiskUsage != before.TotalDiskUsage {
		t.Fatalf("while the file is busy the card keeps the last numbers: %+v vs %+v", info, before)
	}
	release()
	ch.fileMu.Lock()
	ch.Duration = 120
	ch.fileMu.Unlock()
	if ch.ExportInfo().Duration == before.Duration {
		t.Fatal("once the file is free the card shows the new numbers")
	}
}
