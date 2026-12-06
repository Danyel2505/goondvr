package channel

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/chaturbate"
	"github.com/HeapOfChaos/goondvr/server"
)

// A requested cut closes the file at the next segment, and the new file starts with the
// init segment like any other file of the recording.
func TestCutStartsANewFileWithTheInitSegment(t *testing.T) {
	useJournal(t)
	dir := t.TempDir()
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	server.Config.FinalizeMode = "none"
	ch.Config.Pattern = filepath.Join(dir, "{{.Username}}_{{.Sequence}}")
	ch.FileExt = ".mp4"
	ch.monitorRunID = 7

	initSeg := mp4Fixture()
	recordedInit := initSeg // what the recording writes: the init segment as it is normalized
	if n, err := chaturbate.NormalizeFragmentedInitForRecording(initSeg); err == nil {
		recordedInit = n
	}
	frag := func(t uint64) []byte { return mp4Fixture(t)[len(initSeg):] }
	feed := func(b []byte) {
		t.Helper()
		if err := ch.handleSegmentForMonitor(7, b, 1); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (string, []byte) {
		t.Helper()
		name := ch.File.Name()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return name, b
	}

	if err := ch.NextFile(".mp4"); err != nil {
		t.Fatal(err)
	}
	ch.RequestCut() // nothing is written yet: there is nothing to cut
	feed(initSeg)
	feed(frag(1000))
	feed(frag(2000))
	first, a := read()
	if !bytes.Equal(a, append(append(append([]byte{}, recordedInit...), frag(1000)...), frag(2000)...)) {
		t.Fatal("an empty file must not be cut: the first file has the wrong content")
	}

	ch.RequestCut()
	feed(frag(3000))
	second, b := read()
	if second == first {
		t.Fatal("the cut did not start a new file")
	}
	if !bytes.Equal(b, append(append([]byte{}, recordedInit...), frag(3000)...)) {
		t.Fatal("the new file must hold the init segment and the segment that followed the cut")
	}

	feed(frag(4000)) // the request was used up
	if again, _ := read(); again != second {
		t.Fatal("a second file was started without a second request")
	}
	if err := ch.Cleanup(); err != nil {
		t.Fatal(err)
	}
	ch.waitForFinalizations()
	ch.WaitBackground()
}
