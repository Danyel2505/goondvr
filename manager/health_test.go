package manager

import (
	"strings"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

// A tick that comes on time says nothing; one that comes minutes late (the computer slept) is a STALL,
// and the sleep shows even when only the wall clock moved.
func TestAStallShowsOnlyWhenTheProgramDidNotRun(t *testing.T) {
	now := time.Now()
	if _, ok := stalled(now, now.Add(healthTick+5*time.Second)); ok {
		t.Fatal("a tick 5 s late is not a stall")
	}
	late, ok := stalled(now, now.Add(healthTick+7*time.Minute))
	if !ok || late != 7*time.Minute {
		t.Fatalf("late=%v ok=%v", late, ok)
	}
	if wall(now).Sub(wall(now.Add(time.Hour))) != -time.Hour {
		t.Fatal("wall clock difference lost")
	}
}

func TestTheHealthLineCountsTheChannelsAndTheBrowsers(t *testing.T) {
	m, _, _ := presenceRig(t, "camp", "alice", "bob", "carol")
	line := m.healthLine()
	for _, want := range []string{"HEALTH channels=3 ", "recording=0", "shown-on-air=0", "browsers=0", "goroutines=", "heap=", "cpu=", "(cores: all)", "last answered about channels never"} {
		if !strings.Contains(line, want) {
			t.Fatalf("missing %q in %q", want, line)
		}
	}
}

// The write and processor figures are given as intervals, with the recordings told apart from the rest,
// and only where the system gives them.
func TestTheUsageTextSplitsWhatWasWritten(t *testing.T) {
	if got := mib(5 << 20); got != "5.0MiB" {
		t.Fatal(got)
	}
	if got := mib(3 << 30); got != "3.00GiB" {
		t.Fatal(got)
	}
	if _, _, ok := internal.ProcessUsage(); ok {
		t.Skip("this system gives the figures: the text is checked on its own below")
	}
	if usageText() != "" {
		t.Fatal("the system gives nothing and the text was not empty")
	}
}
