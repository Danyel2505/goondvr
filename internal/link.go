package internal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The link to the video servers, judged by how the requests to them go.
//
// On an ordinary connection nothing here changes anything: level 0 is the behaviour the program
// always had. On a connection with a high latency or with cuts (a satellite one, a congested wifi)
// the fixed waits were too short: a segment that arrived after 10 s was given up, a dead connection
// was asked again and again, and the segment that failed was lost for good. The level goes up by
// itself when the requests show it is needed and comes back down when they stop showing it, so the
// user does not have to say which network he is on.

// LinkParams is what the downloads of video do at a level of the link.
type LinkParams struct {
	Level         int
	Timeout       time.Duration // a playlist, whole request
	SegTimeout    time.Duration // a segment, whole request
	Stall         time.Duration // a segment that sends nothing for this long is given up and asked again on a new connection (0: not watched)
	Attempts      int           // downloads of a segment before it is left for the next poll
	RetryDelay    time.Duration // between two downloads of a segment
	PlaylistGrace time.Duration // how long the polls of the playlist may fail because of the network before the recording is closed
	Parallel      int           // segments downloaded at the same time when several are waiting
}

var linkLevels = [3]LinkParams{
	{Level: 0, Timeout: 10 * time.Second, SegTimeout: 10 * time.Second, Stall: 0, Attempts: 3, RetryDelay: 600 * time.Millisecond, PlaylistGrace: 8 * time.Second, Parallel: 1},
	{Level: 1, Timeout: 12 * time.Second, SegTimeout: 25 * time.Second, Stall: 6 * time.Second, Attempts: 4, RetryDelay: time.Second, PlaylistGrace: 30 * time.Second, Parallel: 2},
	{Level: 2, Timeout: 15 * time.Second, SegTimeout: 40 * time.Second, Stall: 8 * time.Second, Attempts: 5, RetryDelay: 1500 * time.Millisecond, PlaylistGrace: 60 * time.Second, Parallel: 3},
}

const (
	linkSamples  = 32                     // latencies kept
	linkMinSeen  = 16                     // latencies needed before they say anything
	linkSlow     = 400 * time.Millisecond // a median above this is a link of high latency
	linkFresh    = 5 * time.Minute        // a latency older than this is not heard
	linkMemory   = 10 * time.Minute       // a failure keeps the level up for this long
	linkBurst    = 2 * time.Minute        // ...and this many in this time raise it to the top
	linkBurstNum = 3
	linkEvery    = time.Second // the level is worked out at most this often
)

var link struct {
	mu       sync.Mutex
	lat      []linkSample // ring of the latest latencies of playlists
	next     int
	fails    []time.Time
	level    int       // the level worked out
	at       time.Time // when
	forced   int       // tests: the level that is kept
	hasForce bool
}

type linkSample struct {
	at time.Time
	d  time.Duration
}

// Link returns the parameters of the level the link is at now.
func Link() LinkParams {
	link.mu.Lock()
	defer link.mu.Unlock()
	return linkLevels[linkLevelLocked(time.Now())]
}

// LinkLatency notes how long a playlist took to answer (the answer is small: this is the latency).
func LinkLatency(d time.Duration) {
	link.mu.Lock()
	defer link.mu.Unlock()
	s := linkSample{at: time.Now(), d: d}
	if len(link.lat) < linkSamples {
		link.lat = append(link.lat, s)
	} else {
		link.lat[link.next] = s
		link.next = (link.next + 1) % linkSamples
	}
}

// LinkFailure notes a request to a video server that failed because of the network (a timeout, a
// reset connection, a transfer that stopped), not because of what the server said.
func LinkFailure() {
	link.mu.Lock()
	defer link.mu.Unlock()
	now := time.Now()
	link.fails = append(link.fails, now)
	link.at = time.Time{} // work the level out again at once
	linkLevelLocked(now)
}

// LinkBehind notes that the watcher of a recording found much more video waiting than a poll of
// the playlist brings on an ordinary link: it cannot keep up, which is what a slow link looks like
// even when no request fails. It counts as a failure of the link.
func LinkBehind() { LinkFailure() }

func linkLevelLocked(now time.Time) int {
	if link.hasForce {
		return link.forced
	}
	if now.Sub(link.at) < linkEvery {
		return link.level
	}
	link.at = now
	// failures: any in the last 10 minutes raises it, a burst raises it to the top
	for len(link.fails) > 0 && now.Sub(link.fails[0]) > linkMemory {
		link.fails = link.fails[1:]
	}
	lv := 0
	if len(link.fails) > 0 {
		lv = 1
	}
	burst := 0
	for _, f := range link.fails {
		if now.Sub(f) <= linkBurst {
			burst++
		}
	}
	if burst >= linkBurstNum {
		lv = 2
	}
	// latency: the median of what was heard lately
	var heard []time.Duration
	for _, s := range link.lat {
		if now.Sub(s.at) <= linkFresh {
			heard = append(heard, s.d)
		}
	}
	if len(heard) >= linkMinSeen {
		slices.Sort(heard)
		if heard[len(heard)/2] >= linkSlow && lv < 1 {
			lv = 1
		}
	}
	if lv != link.level {
		old := link.level
		link.level = lv
		go tellLink(old, lv, linkMedian(heard))
	}
	return lv
}

func linkMedian(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	return d[len(d)/2]
}

// tellLink says in the console, the log file and the event list that the link changed.
func tellLink(from, to int, median time.Duration) {
	switch {
	case to > from && from == 0:
		why := "requests failed or the video piles up"
		if median >= linkSlow {
			why = "latency " + median.Round(10*time.Millisecond).String()
		}
		log.Printf("INFO  the connection to the video servers is slow or unstable (%s): more patience with the downloads (level %d)", why, to)
	case to > from:
		log.Printf("INFO  the connection keeps failing: even more patience with the downloads (level %d)", to)
	case to == 0:
		log.Printf("INFO  the connection to the video servers is back to normal")
	default:
		log.Printf("INFO  the connection improved (level %d)", to)
	}
	Note("link", "", "", strconv.Itoa(to))
}

// SetLinkForTest fixes the level and the table of levels until the returned function is called.
func SetLinkForTest(level int, table *[3]LinkParams) func() {
	link.mu.Lock()
	oldTable, oldHas, oldForced := linkLevels, link.hasForce, link.forced
	if table != nil {
		linkLevels = *table
	}
	link.hasForce, link.forced = level >= 0, level
	link.mu.Unlock()
	return func() {
		link.mu.Lock()
		defer link.mu.Unlock()
		linkLevels, link.hasForce, link.forced = oldTable, oldHas, oldForced
	}
}

// ResetLinkForTest forgets what was heard.
func ResetLinkForTest() {
	link.mu.Lock()
	defer link.mu.Unlock()
	link.lat, link.next, link.fails, link.level, link.at = nil, 0, nil, 0, time.Time{}
}

// errStalled is what a download that sent nothing for too long ends with.
var errStalled = errors.New("the server sent nothing for too long")

// stallBody gives up a download that stops sending: the connection of a satellite or of a wifi
// that moved can go silent without being closed, and the request would wait for its whole timeout.
type stallBody struct {
	rc  io.ReadCloser
	t   *time.Timer
	d   time.Duration
	hit atomic.Bool
}

func newStallBody(rc io.ReadCloser, d time.Duration, cancel context.CancelFunc) *stallBody {
	s := &stallBody{rc: rc, d: d}
	s.t = time.AfterFunc(d, func() { s.hit.Store(true); cancel() })
	return s
}

func (s *stallBody) Read(p []byte) (int, error) {
	n, err := s.rc.Read(p)
	if err != nil {
		s.t.Stop()
	} else if n > 0 {
		s.t.Reset(s.d)
	}
	if err != nil && s.hit.Load() {
		err = fmt.Errorf("%w (%s)", errStalled, s.d)
	}
	return n, err
}

func (s *stallBody) Close() error { s.t.Stop(); return s.rc.Close() }
