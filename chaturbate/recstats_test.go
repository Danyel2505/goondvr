package chaturbate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/grafov/m3u8"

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

// A recording that loses too much video on a slow link ends to start again in a lower quality, but
// only when the channel allows it, there is a lower quality, and the link is not an ordinary one.
func TestRecordingStepsDownWhenTheLinkLosesTooMuch(t *testing.T) {
	oldHold, oldWin := holdMax, statsWindow
	holdMax, statsWindow = 500*time.Millisecond, 2*time.Second
	defer func() { holdMax, statsWindow = oldHold, oldWin }()
	cases := []struct {
		name    string
		level   int
		allowed bool
		lower   int
		want    error
	}{
		{"slow link", 1, true, 720, ErrLinkTooSlow},
		{"ordinary link", 0, true, 720, nil},
		{"not allowed", 1, false, 720, nil},
		{"nothing lower", 1, true, 0, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			useLevel(t, c.level)
			f := newFakeHLS(t, 300*time.Millisecond, 40, false)
			f.fault = func(kind string, seq, n int) string {
				if kind == "video" && seq%2 == 0 {
					return "502"
				}
				return ""
			}
			f.tweak = func(p *Playlist) { p.StepDown, p.Lower = c.allowed, c.lower }
			w := f.watch(t, 7*time.Second)
			if c.want != nil && !errors.Is(w.err, c.want) {
				t.Fatalf("the watcher ended with %v, want %v; says %q", w.err, c.want, w.says)
			}
			if c.want == nil && !errors.Is(w.err, context.DeadlineExceeded) {
				t.Fatalf("the watcher ended with %v, it should have gone on", w.err)
			}
		})
	}
}

func TestLoweredRecordingGoesBackUpWhenTheLinkIsOrdinaryForLong(t *testing.T) {
	old := calmFor
	calmFor = 1 * time.Second
	defer func() { calmFor = old }()
	for _, level := range []int{0, 1} {
		t.Run(fmt.Sprintf("level %d", level), func(t *testing.T) {
			useLevel(t, level)
			f := newFakeHLS(t, 300*time.Millisecond, 8, false)
			f.tweak = func(p *Playlist) { p.StepDown, p.Capped = true, true }
			w := f.watch(t, 4*time.Second)
			if level == 0 && !errors.Is(w.err, ErrLinkRecovered) {
				t.Fatalf("ordinary link for long: ended with %v", w.err)
			}
			if level == 1 && !errors.Is(w.err, context.DeadlineExceeded) {
				t.Fatalf("slow link: it should stay lowered, ended with %v", w.err)
			}
		})
	}
}

func TestPickPlaylistKnowsTheNextLowerQuality(t *testing.T) {
	master := &m3u8.MasterPlaylist{}
	for _, v := range []struct{ res, uri string }{{"1920x1080", "a.m3u8"}, {"1280x720", "b.m3u8"}, {"852x480", "c.m3u8"}} {
		master.Variants = append(master.Variants, &m3u8.Variant{URI: v.uri, VariantParams: m3u8.VariantParams{Resolution: v.res}})
	}
	for want, res := range map[int]int{720: 1080, 480: 720, 0: 480} {
		p, err := PickPlaylist(master, "https://x.test/", res, 30)
		if err != nil || p.Lower != want {
			t.Fatalf("at %dp the lower one is %d (err %v), want %d", res, p.Lower, err, want)
		}
	}
}
