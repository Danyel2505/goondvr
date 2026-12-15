package internal

import (
	"math/bits"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"
)

// The half of the cores that is least busy is chosen, away from the first one on a tie, and a computer
// with too few (or too many) cores is left alone.
func TestTheLeastBusyHalfOfTheCoresIsChosen(t *testing.T) {
	busy := []float64{0.9, 0.8, 0.05, 0.1, 0.6, 0.02, 0.7, 0.3}
	if got := coreList(chooseCores(busy, 0, 0)); got != "2,3,5,7" {
		t.Fatalf("got cores %s", got)
	}
	idle := make([]float64, 8)
	if got := coreList(chooseCores(idle, 0, 0)); got != "4,5,6,7" {
		t.Fatalf("on a tie the last cores come first: %s", got)
	}
	if chooseCores([]float64{0, 0, 0}, 0, 0) != 0 || chooseCores(make([]float64, 65), 0, 0) != 0 {
		t.Fatal("fewer than 4 or more than 64 cores must not be chosen")
	}
	if bits.OnesCount64(chooseCores(make([]float64, 4), 0, 0)) != 2 {
		t.Fatal("4 cores: the half is 2")
	}
}

// The program keeps what it needs: when it uses more than the half, the half grows, but one core
// always stays out.
func TestTheHalfGrowsWithWhatTheProgramNeedsButNeverTakesAllTheCores(t *testing.T) {
	busy := make([]float64, 8)
	if n := bits.OnesCount64(chooseCores(busy, 0, 6)); n != 6 {
		t.Fatalf("need 6: %d cores", n)
	}
	if n := bits.OnesCount64(chooseCores(busy, 0, 20)); n != 7 {
		t.Fatalf("need more than there are: %d cores", n)
	}
}

// The cores change only when the new ones are clearly less busy: a bit of noise does not move it.
func TestTheCoresInUseStayUnlessTheOthersAreClearlyBetter(t *testing.T) {
	cur := uint64(0b00001111) // cores 0-3
	busy := []float64{0.2, 0.2, 0.2, 0.2, 0.1, 0.1, 0.1, 0.1}
	if got := chooseCores(busy, cur, 0); got != cur {
		t.Fatalf("a 10-point gain moved the program to %s", coreList(got))
	}
	busy = []float64{0.9, 0.8, 0.9, 0.8, 0.05, 0.05, 0.05, 0.05}
	if got := coreList(chooseCores(busy, cur, 0)); got != "4,5,6,7" {
		t.Fatalf("a clear gain did not move it: %s", got)
	}
	// if the program needs more cores than it has, it moves at once
	busy = []float64{0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2}
	if bits.OnesCount64(chooseCores(busy, cur, 5)) != 5 {
		t.Fatal("the program needs 5 cores and was kept on 4")
	}
}

type fakeSystem struct {
	mu    sync.Mutex
	load  []float64
	masks []uint64
	procs []int
}

func (f *fakeSystem) install(t *testing.T) {
	oc, os_, op, oe := coreLoad, setCores, setProcs, spareEvery
	coreLoad = func(time.Duration) ([]float64, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.load, nil }
	setCores = func(m uint64) error { f.mu.Lock(); defer f.mu.Unlock(); f.masks = append(f.masks, m); return nil }
	setProcs = func(n int) int { f.mu.Lock(); defer f.mu.Unlock(); f.procs = append(f.procs, n); return 8 }
	spareEvery = 20 * time.Millisecond
	t.Cleanup(func() {
		UseSpareCores(false)
		spareLoops.Wait()
		coreLoad, setCores, setProcs, spareEvery = oc, os_, op, oe
	})
}

func (f *fakeSystem) state() (masks []uint64, procs []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint64(nil), f.masks...), append([]int(nil), f.procs...)
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for " + what)
}

// Turning the option on puts the program on the least busy half and says so to the scheduler of Go; the
// cores follow the load later on; turning it off gives every core back; and while it is off nothing is
// touched.
func TestTheOptionMovesTheProgramFollowsTheLoadAndGivesTheCoresBack(t *testing.T) {
	f := &fakeSystem{load: []float64{0.9, 0.8, 0.05, 0.1, 0.6, 0.02, 0.7, 0.3}}
	f.install(t)

	UseSpareCores(true)
	waitUntil(t, "the first choice", func() bool { m, _ := f.state(); return len(m) == 1 })
	m, p := f.state()
	if coreList(m[0]) != "2,3,5,7" || p[0] != 4 {
		t.Fatalf("cores %s, procs %v", coreList(m[0]), p)
	}
	if got := CoresSummary(); got != "cores: 2,3,5,7 of 8" {
		t.Fatal(got)
	}

	f.mu.Lock()
	f.load = []float64{0.05, 0.05, 0.9, 0.9, 0.05, 0.9, 0.05, 0.9} // the program's cores became the busy ones
	f.mu.Unlock()
	waitUntil(t, "the cores to follow the load", func() bool { m, _ := f.state(); return len(m) == 2 })
	if m, _ = f.state(); coreList(m[1]) != "0,1,4,6" {
		t.Fatalf("followed to %s", coreList(m[1]))
	}

	UseSpareCores(false)
	m, p = f.state()
	if m[len(m)-1] != 0 || p[len(p)-1] != runtime.NumCPU() { // every core back, with the scheduler of Go as it was
		t.Fatalf("not given back: masks %v procs %v", m, p)
	}
	if CoresSummary() != "cores: all" {
		t.Fatal(CoresSummary())
	}
	n := len(m)
	time.Sleep(100 * time.Millisecond)
	if m2, _ := f.state(); len(m2) != n {
		t.Fatal("the loop went on after the option was turned off")
	}
}

// A computer where the cores cannot be chosen (not Windows, or somebody set them) ends the loop
// instead of asking again every few minutes.
func TestTheLoopEndsWhenTheCoresCannotBeChosen(t *testing.T) {
	f := &fakeSystem{}
	f.install(t)
	var calls int
	var mu sync.Mutex
	coreLoad = func(time.Duration) ([]float64, error) { mu.Lock(); calls++; mu.Unlock(); return nil, errOwnCores }
	UseSpareCores(true)
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("asked %d times", calls)
	}
}

// With the option off a program is started as it was, and the lower priority never touches it.
func TestAProgramIsLeftAloneWhileTheOptionIsOff(t *testing.T) {
	UseSpareCores(false)
	cmd := exec.Command("ffmpeg")
	LowPriority(cmd)
	if cmd.SysProcAttr != nil {
		t.Fatal("the attributes of the program were changed with the option off")
	}
}
