package chaturbate

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/grafov/m3u8"

	"github.com/HeapOfChaos/goondvr/internal"
)

// What a recording received and lost of the video, and how the segments came. It is what a log of
// a slow link needs to say how much was lost and why (the link has too much latency, or it cannot
// carry the bitrate), and what decides whether the link can hold the quality being recorded.

// reportEvery is how often the log of the channel says how the video comes, when the link is not an
// ordinary one or something was lost.
var reportEvery = 2 * time.Minute

// statsWindow is the time over which the loss is judged (a variable only so that tests can shorten
// it); statsKeep is what is remembered of it.
var statsWindow = 2 * time.Minute

const statsKeep = 5 * time.Minute

// calmFor is how long the link has to be an ordinary one before a recording that was lowered
// because of it goes back to the quality that was asked for.
var calmFor = 5 * time.Minute

// ErrLinkTooSlow ends a recording that loses too much video so that it starts again in a lower
// quality; ErrLinkRecovered ends one that was lowered for the link when the link has been an
// ordinary one for long, so that it starts again in the quality that was asked for.
var (
	ErrLinkTooSlow   = errors.New("the link cannot carry this quality")
	ErrLinkRecovered = errors.New("the link is an ordinary one again")
)

type statMark struct {
	at        time.Time
	got, lost float64
}

type recStats struct {
	mu    sync.Mutex
	now   func() time.Time // a variable only so that tests can move the clock
	start time.Time

	got, lost float64 // seconds of video written / lost since the start
	pieces    int     // segments lost since the start
	written   int     // segments written since the start
	gapSeen   int     // the highest segment number already counted as missing from the list
	marks     []statMark

	// since the last report
	rep       time.Time
	repGot    float64
	repLost   float64
	repPieces int
	bytes     int
	fastest   float64 // bytes per second of the fastest segment
	took      []time.Duration
}

func newRecStats() *recStats {
	s := &recStats{now: time.Now, gapSeen: -1}
	s.start = s.now()
	s.rep = s.start
	s.marks = []statMark{{at: s.start}}
	return s
}

func (s *recStats) markLocked() {
	t := s.now()
	s.marks = append(s.marks, statMark{t, s.got, s.lost})
	for len(s.marks) > 2 && t.Sub(s.marks[1].at) > statsKeep { // keeps one older than statsKeep as the base
		s.marks = s.marks[1:]
	}
}

// write notes a segment of video that was written.
func (s *recStats) write(seconds float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got += seconds
	s.written++
	s.markLocked()
}

// lose notes n segments that were not written, of which seconds were video.
func (s *recStats) lose(n int, seconds float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost += seconds
	s.pieces += n
	s.markLocked()
}

// fetched notes a segment that was downloaded.
func (s *recStats) fetched(n int, took time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bytes += n
	s.took = append(s.took, took)
	if took > 0 {
		s.fastest = max(s.fastest, float64(n)/took.Seconds())
	}
}

// missing notes the segments that the server no longer listed when the playlist was read: the
// numbers between the last one handled and the first one listed after it (a poll that came late, or
// a segment that was waited for until the server dropped it). listed is every number in the playlist;
// it is only believed when they follow each other, otherwise the numbering is not a count of segments.
// seconds is the length of one segment.
func (s *recStats) missing(last int, listed []int, seconds float64) int {
	if last < 0 || len(listed) == 0 {
		return 0
	}
	for i := 1; i < len(listed); i++ {
		if listed[i] != listed[i-1]+1 {
			return 0
		}
	}
	first := -1
	for _, q := range listed {
		if q > last {
			first = q
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	from := max(last, s.gapSeen)
	if first <= from+1 {
		return 0
	}
	n := first - from - 1
	s.gapSeen = first - 1
	s.lost += float64(n) * seconds
	s.pieces += n
	s.markLocked()
	return n
}

// recent says how much video was written and lost over the last d, and over how long that was
// known (less than d at the start of a recording).
func (s *recStats) recent(d time.Duration) (got, lost float64, span time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.now()
	base := s.marks[0]
	for _, m := range s.marks {
		if t.Sub(m.at) >= d {
			base = m
		}
	}
	return s.got - base.got, s.lost - base.lost, t.Sub(base.at)
}

// tooMuchLost says whether the recording loses so much video that the link cannot be carrying
// this quality: a tenth or more of the last two minutes, in a link that is not an ordinary one.
func (s *recStats) tooMuchLost() bool {
	if internal.Link().Level == 0 {
		return false
	}
	got, lost, span := s.recent(statsWindow)
	return span >= statsWindow*9/10 && got+lost > 0 && lost >= 0.1*(got+lost)
}

// report tells the log of the channel how the video came since the last report, when the link is
// not an ordinary one or something was lost. It says nothing on an ordinary link without losses.
func (s *recStats) report(say func(string, ...any)) {
	s.mu.Lock()
	t := s.now()
	every := t.Sub(s.rep)
	if every < reportEvery {
		s.mu.Unlock()
		return
	}
	got, lost, pieces := s.got-s.repGot, s.lost-s.repLost, s.pieces-s.repPieces
	bytes, fastest, took := s.bytes, s.fastest, slices.Clone(s.took)
	s.rep, s.repGot, s.repLost, s.repPieces = t, s.got, s.lost, s.pieces
	s.bytes, s.fastest, s.took = 0, 0, nil
	s.mu.Unlock()

	level := internal.Link().Level
	if level == 0 && pieces == 0 {
		return
	}
	mbit := float64(bytes) * 8 / 1e6 / every.Seconds()
	var med, worst time.Duration
	if len(took) > 0 {
		slices.Sort(took)
		med, worst = took[len(took)/2], took[len(took)-1]
	}
	say("video of the last %d s: %.0f s received, %.0f s lost in %d segment(s) (%.0f %% lost); %.1f Mbit/s received, the fastest segment came at %.1f Mbit/s; a segment took %s on median and %s at most (link level %d)",
		int(every.Seconds()), got, lost, pieces, pct(lost, got+lost), mbit, fastest*8/1e6,
		med.Round(10*time.Millisecond), worst.Round(10*time.Millisecond), level)
}

// final tells the log of the channel how much of the video was lost in the whole recording, when any was.
func (s *recStats) final(say func(string, ...any)) {
	s.mu.Lock()
	got, lost, pieces := s.got, s.lost, s.pieces
	s.mu.Unlock()
	if pieces > 0 {
		say("this recording received %.0f s of video and lost %.0f s in %d segment(s) (%.1f %% lost)", got, lost, pieces, pct(lost, got+lost))
	}
}

func pct(a, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return 100 * a / whole
}

// meanDuration is the length of a segment of the playlist, as far as the playlist says.
func meanDuration(segs []*m3u8.MediaSegment) float64 {
	var sum float64
	var n int
	for _, v := range segs {
		if v != nil {
			sum += v.Duration
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// calm is since when the link has been an ordinary one, for a recording in a lowered quality.
type calm struct{ since time.Time }

// stepCheck says whether the recording has to end to start again in another quality (see
// ErrLinkTooSlow and ErrLinkRecovered). It is nil when the channel does not allow it, when there
// is no lower quality, and always on an ordinary link.
func (p *Playlist) stepCheck(rs *recStats, c *calm) error {
	if !p.StepDown {
		return nil
	}
	if p.Lower > 0 && rs.tooMuchLost() {
		return ErrLinkTooSlow
	}
	if !p.Capped {
		return nil
	}
	switch now := time.Now(); {
	case internal.Link().Level > 0:
		c.since = time.Time{}
	case c.since.IsZero():
		c.since = now
	case now.Sub(c.since) >= calmFor:
		return ErrLinkRecovered
	}
	return nil
}

// FastStepForTest makes the waits of the watchers and the time to judge the loss short, so that a
// test of another package can see a recording change its quality in seconds.
func FastStepForTest() func() {
	oh, ow, oe, or, oc := holdMax, statsWindow, pollEvery, pollRetry, calmFor
	holdMax, statsWindow, pollEvery, pollRetry, calmFor = 500*time.Millisecond, 2*time.Second, 150*time.Millisecond, 200*time.Millisecond, time.Second
	return func() { holdMax, statsWindow, pollEvery, pollRetry, calmFor = oh, ow, oe, or, oc }
}
