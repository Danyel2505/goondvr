package chaturbate

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

func TestMissingCountsEachSegmentOnce(t *testing.T) {
	s := newRecStats()
	if n := s.missing(-1, []int{5, 6, 7}, 2); n != 0 {
		t.Fatalf("at the start nothing is missing, got %d", n)
	}
	if n := s.missing(100, []int{101, 102, 103}, 2); n != 0 {
		t.Fatalf("the next ones follow: %d", n)
	}
	if n := s.missing(100, []int{106, 107, 108, 109, 110}, 2); n != 5 {
		t.Fatalf("101..105 were not listed: %d", n)
	}
	// 106 failed and was held, the playlist moved on: only what was not counted yet is new
	if n := s.missing(100, []int{108, 109, 110, 111}, 2); n != 2 {
		t.Fatalf("106 and 107 are new, 101..105 were counted: %d", n)
	}
	if s.pieces != 7 || s.lost != 14 {
		t.Fatalf("pieces %d, lost %.0f s", s.pieces, s.lost)
	}
	if n := s.missing(100, []int{120, 122, 123}, 2); n != 0 {
		t.Fatalf("numbers that do not follow each other are not a count: %d", n)
	}
}

func TestTooMuchLostNeedsASlowLinkAndTwoMinutes(t *testing.T) {
	clock := time.Now()
	s := newRecStats()
	s.now = func() time.Time { return clock }
	s.start, s.rep = clock, clock
	s.marks = []statMark{{at: clock}}
	feed := func(seconds int, lostOf10 int) { // every 10 s of video, lostOf10 of them are lost
		for i := 0; i < seconds/10; i++ {
			clock = clock.Add(10 * time.Second)
			s.write(float64(10 - lostOf10))
			if lostOf10 > 0 {
				s.lose(1, float64(lostOf10))
			}
		}
	}

	internal.ResetLinkForTest()
	defer internal.SetLinkForTest(0, quickTable())()
	feed(130, 2)
	if s.tooMuchLost() {
		t.Fatal("an ordinary link is never judged")
	}
	internal.SetLinkForTest(1, quickTable())
	if !s.tooMuchLost() {
		got, lost, span := s.recent(statsWindow)
		t.Fatalf("20 %% lost over %s (%.0f/%.0f) on a slow link should count", span, lost, got)
	}
	feed(130, 0)
	if s.tooMuchLost() {
		t.Fatal("two minutes without loss: the link holds the quality now")
	}
	s2 := newRecStats()
	s2.now = func() time.Time { return clock }
	s2.start, s2.rep = clock, clock
	s2.marks = []statMark{{at: clock}}
	clock = clock.Add(60 * time.Second)
	s2.lose(3, 50)
	if s2.tooMuchLost() {
		t.Fatal("a minute of recording is too little to judge")
	}
}

func TestReportSaysNothingOnAnOrdinaryLinkWithoutLoss(t *testing.T) {
	old := reportEvery
	reportEvery = 0
	defer func() { reportEvery = old }()
	var said []string
	say := func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }

	defer internal.SetLinkForTest(0, quickTable())()
	s := newRecStats()
	s.write(2)
	s.fetched(500_000, 800*time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	s.report(say)
	s.final(say)
	if len(said) != 0 {
		t.Fatalf("said %q", said)
	}

	s.lose(2, 4)
	time.Sleep(5 * time.Millisecond)
	s.report(say)
	s.final(say)
	all := strings.Join(said, "|")
	if len(said) != 2 || !strings.Contains(all, "lost 4 s in 2 segment(s)") || !strings.Contains(all, "this recording received 2 s of video and lost 4 s") {
		t.Fatalf("said %q", said)
	}
}

// What the server drops while a segment is waited for, or while a poll is late, is counted once as lost.
func TestWatcherCountsWhatTheServerDropped(t *testing.T) {
	cases := map[string]func(kind string, seq, n int) string{
		"a segment waited for until it left the list": func(kind string, seq, n int) string {
			if kind == "video" && seq == 6 {
				return "502"
			}
			return ""
		},
		"a late poll": func(kind string, seq, n int) string {
			if kind == "playlist" && n == 6 {
				return "slow:1800"
			}
			return ""
		},
	}
	for name, fault := range cases {
		t.Run(name, func(t *testing.T) {
			useLevel(t, 1)
			f := newFakeHLS(t, 300*time.Millisecond, 4, false)
			f.fault = fault
			w := f.watch(t, 5*time.Second)
			missing, ordered := w.gaps()
			if !ordered || len(missing) == 0 {
				t.Fatalf("segments %v, missing %v, in order %v", w.segs, missing, ordered)
			}
			final := w.says[len(w.says)-1]
			if !strings.Contains(final, "this recording received") || !strings.Contains(final, fmt.Sprintf("in %d segment(s)", len(missing))) {
				t.Fatalf("the final line should count the %d missing %v: %q", len(missing), missing, w.says)
			}
		})
	}
}
