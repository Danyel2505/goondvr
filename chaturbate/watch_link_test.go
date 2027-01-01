package chaturbate

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
)

// fakeHLS is a live stream: a new segment every segDur, the last `window` of them in the playlist.
// Requests can be made to fail, hang, be cut or be slow, to look like a link that is far away or that cuts.
type fakeHLS struct {
	srv    *httptest.Server
	start  time.Time
	segDur time.Duration
	window int
	muxed  bool

	tweak func(p *Playlist) // changes the playlist that watch builds

	mu       sync.Mutex
	fault    func(kind string, seq int, n int) string // kind "playlist"/"video"/"audio"/"init"; n counts the requests of that segment; returns "", "502", "cut", "hang" or "slow:<ms>"
	requests map[string]int
}

func newFakeHLS(t *testing.T, segDur time.Duration, window int, muxed bool) *fakeHLS {
	f := &fakeHLS{start: time.Now(), segDur: segDur, window: window, muxed: muxed, requests: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHLS) head() int { return int(time.Since(f.start)/f.segDur) + 1 } // newest segment

var segNum = regexp.MustCompile(`(?:seg_(?:\d+_)?|chunk_)(\d+)`)

func (f *fakeHLS) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	kind, seq := "", 0
	switch {
	case strings.HasSuffix(path, ".m3u8"):
		kind = "playlist"
	case strings.Contains(path, "init"):
		kind = "init"
	case strings.Contains(path, "audio"):
		kind = "audio"
	default:
		kind = "video"
	}
	if m := segNum.FindStringSubmatch(path); m != nil {
		seq, _ = strconv.Atoi(m[1])
	}
	f.mu.Lock()
	key := kind + strconv.Itoa(seq)
	f.requests[key]++
	n := f.requests[key]
	fault := f.fault
	f.mu.Unlock()
	if fault != nil {
		switch k := fault(kind, seq, n); {
		case k == "cut":
			if hj, ok := w.(http.Hijacker); ok {
				c, _, _ := hj.Hijack()
				c.(*net.TCPConn).SetLinger(0) // a reset, not a polite close
				c.Close()
			}
			return
		case k == "hang":
			w.Header().Set("Content-Length", "100000")
			w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			return
		case strings.HasPrefix(k, "slow:"):
			ms, _ := strconv.Atoi(k[5:])
			time.Sleep(time.Duration(ms) * time.Millisecond)
		case k != "":
			code, _ := strconv.Atoi(k)
			http.Error(w, "bad", code)
			return
		}
	}
	switch kind {
	case "playlist":
		f.playlist(w, strings.Contains(path, "audio"))
	case "init":
		if strings.Contains(path, "audio") {
			w.Write(initFixture(1, 1000, true))
		} else {
			w.Write(initFixture(1, 1000, false))
		}
	default:
		if seq < 1 || seq > f.head() || seq <= f.head()-f.window-2 { // not made yet, or gone from the server
			http.NotFound(w, r)
			return
		}
		if f.muxed {
			w.Write(segFixture(1, uint64(seq)*300, 600))
			return
		}
		w.Write(append([]byte(fmt.Sprintf("SEG%06d|", seq)), bytes.Repeat([]byte{'x'}, 600)...))
	}
}

func (f *fakeHLS) playlist(w http.ResponseWriter, audio bool) {
	head := f.head()
	first := max(1, head-f.window+1)
	var sb strings.Builder
	fmt.Fprintf(&sb, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
	if f.muxed {
		if audio {
			sb.WriteString("#EXT-X-MAP:URI=\"init_audio.mp4\"\n")
		} else {
			sb.WriteString("#EXT-X-MAP:URI=\"init_video.mp4\"\n")
		}
	}
	for s := first; s <= head; s++ {
		fmt.Fprintf(&sb, "#EXTINF:%.3f,\n", f.segDur.Seconds())
		switch {
		case f.muxed && audio:
			fmt.Fprintf(&sb, "seg_1_%d_audio_llhls.m4s\n", s)
		case f.muxed:
			fmt.Fprintf(&sb, "seg_1_%d_video_llhls.m4s\n", s)
		default:
			fmt.Fprintf(&sb, "chunk_%d.ts\n", s)
		}
	}
	w.Write([]byte(sb.String()))
}

func initFixture(trackID, timescale uint32, audio bool) []byte {
	be := func(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
	tkhdBody := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhdBody[12:], trackID)
	mdhdBody := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdBody[12:], timescale)
	trexBody := make([]byte, 24)
	binary.BigEndian.PutUint32(trexBody[4:], trackID)
	trak := testBox("trak", testBox("tkhd", tkhdBody), testBox("mdia", testBox("mdhd", mdhdBody)))
	_ = be
	return append(testBox("ftyp", []byte("isom"), make([]byte, 8)),
		testBox("moov", testBox("mvhd", make([]byte, 100)), trak, testBox("mvex", testBox("trex", trexBody)))...)
}

// watch runs a watcher on the stream for d and returns what it delivered, in order, and how it ended.
type watched struct {
	mu   sync.Mutex
	segs []int // the number of each segment (video-only) or tfdt/300 (muxed)
	says []string
	err  error
}

func (f *fakeHLS) watch(t *testing.T, d time.Duration) *watched {
	t.Helper()
	old := server.Config
	server.Config = &entity.Config{}
	t.Cleanup(func() { server.Config = old })
	w := &watched{}
	p := &Playlist{
		PlaylistURL: f.srv.URL + "/live/playlist.m3u8",
		RootURL:     f.srv.URL + "/live/",
		FileExt:     ".ts",
		Client:      internal.NewMediaReq(),
		Say: func(format string, a ...any) {
			w.mu.Lock()
			w.says = append(w.says, fmt.Sprintf(format, a...))
			w.mu.Unlock()
		},
	}
	if f.muxed {
		p.PlaylistURL = f.srv.URL + "/live/video/playlist.m3u8"
		p.AudioPlaylistURL = f.srv.URL + "/live/audio/playlist.m3u8"
		p.FileExt = ".mp4"
	}
	if f.tweak != nil {
		f.tweak(p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	w.err = p.WatchSegments(ctx, func(b []byte, duration float64) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		if f.muxed {
			if tf, ok := extractMoofFirstTfdt(b); ok && duration > 0 {
				w.segs = append(w.segs, int(tf/300))
			}
			return nil
		}
		if len(b) > 9 && bytes.HasPrefix(b, []byte("SEG")) {
			n, _ := strconv.Atoi(string(b[3:9]))
			w.segs = append(w.segs, n)
		}
		return nil
	})
	return w
}

// gaps lists the numbers missing between the first and the last segment written, and tells whether the order was kept.
func (w *watched) gaps() (missing []int, inOrder bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	inOrder = true
	for i := 1; i < len(w.segs); i++ {
		if w.segs[i] <= w.segs[i-1] {
			inOrder = false
		}
		for m := w.segs[i-1] + 1; m < w.segs[i]; m++ {
			missing = append(missing, m)
		}
	}
	return
}

// quickTable is the table of levels with its waits cut down so that the tests do not take minutes.
func quickTable() *[3]internal.LinkParams {
	return &[3]internal.LinkParams{
		{Level: 0, Timeout: 2 * time.Second, SegTimeout: 2 * time.Second, Attempts: 3, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 2 * time.Second, Parallel: 1},
		{Level: 1, Timeout: 2 * time.Second, SegTimeout: 3 * time.Second, Stall: 700 * time.Millisecond, Attempts: 4, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 6 * time.Second, Parallel: 2},
		{Level: 2, Timeout: 2 * time.Second, SegTimeout: 4 * time.Second, Stall: 700 * time.Millisecond, Attempts: 5, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 10 * time.Second, Parallel: 3},
	}
}

func useLevel(t *testing.T, level int) {
	t.Helper()
	oldEvery, oldRetry := pollEvery, pollRetry
	pollEvery, pollRetry = 150*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { pollEvery, pollRetry = oldEvery, oldRetry })
	internal.ResetLinkForTest()
	t.Cleanup(SetLinkForTestHelper(level))
}

func SetLinkForTestHelper(level int) func() { return internal.SetLinkForTest(level, quickTable()) }

func TestOrdinaryLinkWritesEverythingInOrder(t *testing.T) {
	for _, muxed := range []bool{false, true} {
		t.Run(fmt.Sprintf("muxed=%v", muxed), func(t *testing.T) {
			useLevel(t, 0)
			f := newFakeHLS(t, 300*time.Millisecond, 8, muxed)
			w := f.watch(t, 4500*time.Millisecond)
			missing, ordered := w.gaps()
			if !errors.Is(w.err, context.DeadlineExceeded) {
				t.Fatalf("the watcher ended with %v", w.err)
			}
			if len(w.segs) < 8 || len(missing) != 0 || !ordered {
				t.Fatalf("segments %v, missing %v, in order %v", w.segs, missing, ordered)
			}
		})
	}
}

// The failure that used to lose a segment for good: three attempts fail, the next poll finds the
// segment still listed and writes it.
func TestSegmentThatFailsAtFirstIsNotLost(t *testing.T) {
	for _, muxed := range []bool{false, true} {
		t.Run(fmt.Sprintf("muxed=%v", muxed), func(t *testing.T) {
			useLevel(t, 0)
			f := newFakeHLS(t, 300*time.Millisecond, 8, muxed)
			f.fault = func(kind string, seq, n int) string {
				if (kind == "video" || kind == "audio") && seq == 5 && n <= 3 { // the three attempts of a poll
					return "cut"
				}
				return ""
			}
			w := f.watch(t, 5*time.Second)
			missing, ordered := w.gaps()
			if len(missing) != 0 || !ordered || len(w.segs) < 8 {
				t.Fatalf("segments %v, missing %v, in order %v, says %q", w.segs, missing, ordered, w.says)
			}
		})
	}
}

// A link where each answer takes longer than a segment lasts cannot be followed one download after
// another; at level 1 two go at the same time and nothing is lost.
func TestSlowLinkKeepsUpWithParallelDownloads(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 6 s")
	}
	slow := func(kind string, seq, n int) string {
		if kind == "video" || kind == "audio" {
			return "slow:450"
		}
		return ""
	}
	useLevel(t, 1)
	f := newFakeHLS(t, 300*time.Millisecond, 8, false)
	f.fault = slow
	w := f.watch(t, 6*time.Second)
	missing, ordered := w.gaps()
	if len(missing) != 0 || !ordered || len(w.segs) < 14 {
		t.Fatalf("level 1: %d segments, missing %v, in order %v", len(w.segs), missing, ordered)
	}
}

// A cut of the network longer than the old 10 s of patience (here: than the grace of level 0) must
// not close the recording when the link is at a level that waits for it.
func TestCutOfTheNetworkDoesNotCloseTheRecordingAtAPatientLevel(t *testing.T) {
	cutFor := func(f *fakeHLS, from, to time.Duration) {
		f.fault = func(kind string, seq, n int) string {
			if el := time.Since(f.start); el >= from && el < to {
				return "cut"
			}
			return ""
		}
	}
	t.Run("level 0 closes it, as before", func(t *testing.T) {
		useLevel(t, 0)
		f := newFakeHLS(t, 300*time.Millisecond, 8, false)
		cutFor(f, 1500*time.Millisecond, 9*time.Second)
		w := f.watch(t, 8*time.Second) // five failures, 200 ms apart, and the 2 s of grace
		if w.err == nil || errors.Is(w.err, context.DeadlineExceeded) {
			t.Fatalf("expected the watcher to give up, got %v", w.err)
		}
	})
	t.Run("level 1 waits and goes on", func(t *testing.T) {
		useLevel(t, 1)
		f := newFakeHLS(t, 300*time.Millisecond, 8, false)
		cutFor(f, 1500*time.Millisecond, 5500*time.Millisecond)
		w := f.watch(t, 9*time.Second)
		if !errors.Is(w.err, context.DeadlineExceeded) {
			t.Fatalf("the recording was closed: %v", w.err)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.segs) < 12 || w.segs[len(w.segs)-1] < 25 {
			t.Fatalf("it did not go on after the cut: %v", w.segs)
		}
		said := strings.Join(w.says, "|")
		if !strings.Contains(said, "is back after") {
			t.Fatalf("the channel log was not told that the connection came back: %q", w.says)
		}
	})
}

// A download that stops sending is given up at the stall time of the level and asked again.
func TestStalledSegmentIsAskedAgainOnANewConnection(t *testing.T) {
	useLevel(t, 1)
	f := newFakeHLS(t, 300*time.Millisecond, 8, false)
	f.fault = func(kind string, seq, n int) string {
		if kind == "video" && seq == 4 && n == 1 {
			return "hang"
		}
		return ""
	}
	w := f.watch(t, 5*time.Second)
	missing, ordered := w.gaps()
	if len(missing) != 0 || !ordered || len(w.segs) < 8 {
		t.Fatalf("segments %v, missing %v, in order %v", w.segs, missing, ordered)
	}
}

// One segment that never works is given up after holdMax, and the rest of the stream goes on.
func TestSegmentThatNeverWorksIsGivenUp(t *testing.T) {
	old := holdMax
	holdMax = 1200 * time.Millisecond
	defer func() { holdMax = old }()
	useLevel(t, 0)
	f := newFakeHLS(t, 300*time.Millisecond, 40, false) // a window that keeps it listed
	f.fault = func(kind string, seq, n int) string {
		if kind == "video" && seq == 6 {
			return "502"
		}
		return ""
	}
	w := f.watch(t, 7*time.Second)
	missing, ordered := w.gaps()
	if len(w.segs) < 10 || !ordered || len(missing) != 1 || missing[0] != 6 {
		t.Fatalf("segments %v, missing %v, in order %v", w.segs, missing, ordered)
	}
}

func TestPollFailuresCloseTheRecordingOnlyWhenNothingWouldPass(t *testing.T) {
	defer internal.SetLinkForTest(0, quickTable())()
	p := &Playlist{}
	var f pollFails
	for i := 1; i <= 4; i++ {
		if f.bad(p, errors.New("x"), false) {
			t.Fatalf("closed at failure %d", i)
		}
	}
	if !f.bad(p, errors.New("x"), false) {
		t.Fatal("five answers that do not pass must close it")
	}
	f = pollFails{}
	for i := 1; i <= 5; i++ { // the network, for less than the grace (2 s at level 0 here)
		if f.bad(p, errors.New("timeout"), true) {
			t.Fatalf("a network failure closed it at %d, before the grace", i)
		}
	}
	f.since = time.Now().Add(-3 * time.Second)
	if !f.bad(p, errors.New("timeout"), true) {
		t.Fatal("a network failure that outlasted the grace must close it")
	}
	if networkErr(internal.ErrNotFound) || !networkErr(errors.New("client do: timeout")) {
		t.Fatal("networkErr classifies wrongly")
	}
}

// A link where the playlists are fast but each segment takes longer than it lasts fails no request,
// and still the level has to go up: the watcher sees the video pile up.
func TestFallingBehindRaisesTheLevel(t *testing.T) {
	oldEvery, oldRetry := pollEvery, pollRetry
	pollEvery, pollRetry = 150*time.Millisecond, 200*time.Millisecond
	defer func() { pollEvery, pollRetry = oldEvery, oldRetry }()
	internal.ResetLinkForTest()
	defer internal.ResetLinkForTest()
	table := quickTable()
	defer internal.SetLinkForTest(-1, table)() // the table, but the level is the real one
	oldBehind := behindBy
	behindBy = 1.0
	defer func() { behindBy = oldBehind }()
	f := newFakeHLS(t, 100*time.Millisecond, 100, false)
	f.fault = func(kind string, seq, n int) string {
		if kind == "video" {
			return "slow:250"
		}
		return ""
	}
	f.watch(t, 7*time.Second)
	if got := internal.Link().Level; got < 1 {
		t.Fatalf("level %d after 7 s of falling behind", got)
	}
}
