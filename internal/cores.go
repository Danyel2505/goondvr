package internal

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os/exec"
	"runtime"
	"runtime/metrics"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// An option (off by default): keep the program on the less busy half of the cores of the computer, so
// that the busy ones stay free for what the person is doing. The load of every core is looked at when
// it is turned on and every spareEvery after that; the cores change only when the new ones are clearly
// less busy, so the program does not hop around. The recordings keep what they need: the half is never
// less than 2 cores, and it grows when the program itself is using more than that.
// (Windows only; elsewhere the option does nothing. Programs started by this one, like ffmpeg, inherit
// the cores, and the heavy ones also run with a lower priority while the option is on.)

var (
	spareEvery = 5 * time.Minute
	spareHold  = 0.15 // the new cores must be this much less busy (on average) than the ones in use

	// The system, swapped by the tests.
	coreLoad = sampleCoreLoad // busy fraction (0..1) of every core over d
	setCores = applyCores     // 0 = give every core back
	setProcs = runtime.GOMAXPROCS
)

var (
	errNoCores  = errors.New("choosing cores is only done on Windows")
	errOwnCores = errors.New("the cores of the program were already set from outside (affinity): left alone")
)

var spare struct {
	mu   sync.Mutex
	stop chan struct{} // closed to end the loop; nil when it is not running
	mask uint64        // cores in use; 0 = every core
	n    int           // cores of the computer, once seen
}

var spareOn atomic.Bool
var spareLoops sync.WaitGroup // only the tests wait for it

// UseSpareCores turns the option on or off (it can be called again with the same value).
func UseSpareCores(on bool) {
	spare.mu.Lock()
	defer spare.mu.Unlock()
	spareOn.Store(on)
	if on == (spare.stop != nil) {
		return
	}
	if !on {
		close(spare.stop)
		spare.stop = nil
		if spare.mask != 0 { // every core back
			if err := setCores(0); err != nil {
				Diag("CORES could not give every core back: %v", err)
			}
			setProcs(runtime.NumCPU())
			spare.mask = 0
			Diag("CORES the option is off: the program may use every core again")
		}
		return
	}
	stop := make(chan struct{})
	spare.stop = stop
	every := spareEvery
	spareLoops.Add(1)
	go func() {
		defer spareLoops.Done()
		meter := &cpuMeter{}
		meter.read() // what the program used before this is not what it needs now
		for first := true; ; first = false {
			if !first {
				select {
				case <-stop:
					return
				case <-time.After(every):
				}
			}
			if !spareStep(stop, meter) {
				return
			}
		}
	}()
}

// spareStep looks at the cores once and moves the program if that is worth it. It says whether the
// loop should go on.
func spareStep(stop chan struct{}, meter *cpuMeter) bool {
	load, err := coreLoad(time.Second)
	if err != nil {
		Diag("CORES not chosen: %v", err)
		return !errors.Is(err, errNoCores) && !errors.Is(err, errOwnCores)
	}
	need := 0
	if busy, ok := meter.read(); ok {
		need = int(math.Ceil(busy)) + 1
	}
	spare.mu.Lock()
	defer spare.mu.Unlock()
	if spare.stop != stop { // turned off while the cores were being looked at
		return false
	}
	if spare.n == 0 {
		spare.n = len(load)
		if chooseCores(load, 0, 0) == 0 {
			Diag("CORES %d cores: nothing to choose from (it needs 4 to 64); every core is used", len(load))
		}
	}
	mask := chooseCores(load, spare.mask, need)
	if mask == 0 || mask == spare.mask {
		return true
	}
	if err := setCores(mask); err != nil {
		Diag("CORES could not set the cores: %v", err)
		return true
	}
	spare.mask = mask
	setProcs(bits.OnesCount64(mask))
	Diag("CORES the program now runs on cores %s of %d (busy: %s)", coreList(mask), len(load), percents(load))
	return true
}

// chooseCores picks the half (at least need, at least 2, never all) of the cores that is least busy,
// or returns cur when that is not clearly better. 0 means "do not choose" (fewer than 4 cores, or more
// than the 64 a mask holds).
func chooseCores(busy []float64, cur uint64, need int) uint64 {
	n := len(busy)
	if n < 4 || n > 64 {
		return 0
	}
	k := min(max((n+1)/2, need), n-1)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		if busy[idx[a]] != busy[idx[b]] {
			return busy[idx[a]] < busy[idx[b]]
		}
		return idx[a] > idx[b] // on a tie, away from the first core, where Windows leans most
	})
	var cand uint64
	for _, i := range idx[:k] {
		cand |= 1 << uint(i)
	}
	if cur != 0 && cur != cand && bits.OnesCount64(cur) >= k && meanBusy(busy, cur)-meanBusy(busy, cand) < spareHold {
		return cur
	}
	return cand
}

func meanBusy(busy []float64, mask uint64) float64 {
	sum, n := 0.0, 0
	for i, b := range busy {
		if mask&(1<<uint(i)) != 0 {
			sum += b
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func coreList(mask uint64) string {
	var l []string
	for i := 0; i < 64; i++ {
		if mask&(1<<uint(i)) != 0 {
			l = append(l, fmt.Sprint(i))
		}
	}
	return strings.Join(l, ",")
}

func percents(busy []float64) string {
	l := make([]string, len(busy))
	for i, b := range busy {
		l[i] = fmt.Sprintf("%.0f%%", b*100)
	}
	return strings.Join(l, " ")
}

// CoresSummary says which cores the program is on, for the log.
func CoresSummary() string {
	spare.mu.Lock()
	defer spare.mu.Unlock()
	if spare.mask == 0 {
		return "cores: all"
	}
	return fmt.Sprintf("cores: %s of %d", coreList(spare.mask), spare.n)
}

// LowPriority makes a program that is about to start (ffmpeg doing a long transcode) yield to the
// rest of the computer, while the option is on.
func LowPriority(cmd *exec.Cmd) {
	if spareOn.Load() {
		lowPrio(cmd)
	}
}

// cpuMeter says how many cores' worth of work the program (the Go part) did since the last time.
type cpuMeter struct{ idle, total float64 }

func (m *cpuMeter) read() (cores float64, ok bool) {
	s := []metrics.Sample{{Name: "/cpu/classes/idle:cpu-seconds"}, {Name: "/cpu/classes/total:cpu-seconds"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindFloat64 || s[1].Value.Kind() != metrics.KindFloat64 {
		return 0, false
	}
	idle, total := s[0].Value.Float64(), s[1].Value.Float64()
	pi, pt := m.idle, m.total
	m.idle, m.total = idle, total
	if pt == 0 || total <= pt {
		return 0, false
	}
	return (1 - (idle-pi)/(total-pt)) * float64(runtime.GOMAXPROCS(0)), true
}

// OwnLoad says how much of the computer the program used since the last call, for the log.
var ownMeter cpuMeter
var ownMu sync.Mutex

func OwnLoad() string {
	ownMu.Lock()
	defer ownMu.Unlock()
	c, ok := ownMeter.read()
	if !ok {
		return "cpu=?"
	}
	return fmt.Sprintf("cpu=%.2f cores", c)
}
