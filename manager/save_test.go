package manager

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/persist"
	"github.com/HeapOfChaos/goondvr/server"
)

// saveRig is a manager whose channel list really goes to a (slow) disk in a temporary folder.
func saveRig(t *testing.T, syncDelay time.Duration, names ...string) (*Manager, *atomic.Int32) {
	t.Helper()
	m, _, _ := presenceRig(t, "camp", names...)
	server.Config.Username = "" // presenceRig turns saving off (single-channel run)
	server.Config.Interval = 1  // minutes between two looks at an offline channel (a monitor that starts must not spin)

	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	oldSync := persist.SyncFile
	syncs := &atomic.Int32{}
	persist.SyncFile = func(f *os.File) error {
		syncs.Add(1)
		time.Sleep(syncDelay) // a busy disk: recordings are being written
		return f.Sync()
	}
	t.Cleanup(func() {
		waitFor(t, "the background saves to end", func() bool { return !m.savesRunning() })
		persist.SyncFile = oldSync
		_ = os.Chdir(old)
	})
	return m, syncs
}

// The Pause and Resume buttons used to answer only after the whole channel list
// had been written and flushed to the disk; behind the writes that the recordings
// ask for, a click waited for seconds.
func TestPauseAndResumeDoNotWaitForTheDisk(t *testing.T) {
	const slow = 300 * time.Millisecond
	m, _ := saveRig(t, slow, "alice")
	id := entity.ChannelID("chaturbate", "alice")

	for _, step := range []struct {
		name string
		act  func(string) error
	}{{"resume", m.ResumeChannel}, {"pause", m.PauseChannel}} {
		start := time.Now()
		if err := step.act(id); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > slow/3 {
			t.Fatalf("%s took %v with a disk that needs %v to flush", step.name, d, slow)
		}
		if step.name == "resume" { // the monitor starts in its own goroutine: let it, then pause
			v, _ := m.Channels.Load(id)
			waitFor(t, "the channel to start", func() bool { return !v.(*channel.Channel).Paused() })
		}
	}
	waitFor(t, "the paused state to reach the file", func() bool {
		b, _ := os.ReadFile("conf/channels.json")
		return strings.Contains(string(b), `"is_paused": true`)
	})
}

// Many changes at the same time (a dozen channels going off the air together) cost
// one write that is running and one that follows it, not one write each.
func TestSavesAskedAtTheSameTimeAreMerged(t *testing.T) {
	m, syncs := saveRig(t, 100*time.Millisecond, "alice")
	for i := 0; i < 50; i++ {
		m.SaveConfigSoon()
	}
	waitFor(t, "the saves to end", func() bool { return !m.savesRunning() })
	if n := syncs.Load(); n < 1 || n > 2 {
		t.Fatalf("50 requests made %d writes, want 1 or 2", n)
	}
	if _, err := os.Stat("conf/channels.json"); err != nil {
		t.Fatalf("the list was not written: %v", err)
	}
}

// The recording method chosen in the page is still there after a restart, and a settings file
// from before the option leaves what the command line said.
func TestRecordMethodSurvivesARestart(t *testing.T) {
	t.Chdir(t.TempDir())
	oldCfg := server.Config
	t.Cleanup(func() { server.Config = oldCfg })

	server.Config = &entity.Config{RecordMethod: entity.RecordOptimized}
	if err := SaveSettings(); err != nil {
		t.Fatal(err)
	}
	server.Config = &entity.Config{RecordMethod: entity.RecordClassic}
	if err := LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if server.Config.RecordMethod != entity.RecordOptimized {
		t.Fatalf("the method was not restored: %q", server.Config.RecordMethod)
	}

	if err := os.WriteFile("conf/settings.json", []byte(`{"finalize_mode":"none"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	server.Config = &entity.Config{RecordMethod: entity.RecordOptimized} // --record-method=optimized
	if err := LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if server.Config.RecordMethod != entity.RecordOptimized {
		t.Fatalf("an old settings file must not change the method: %q", server.Config.RecordMethod)
	}
}
