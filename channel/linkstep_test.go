package channel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/chaturbate"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/HeapOfChaos/goondvr/site"
)

// fixedSite says that the channel is on the air at the address of a master playlist.
type fixedSite struct{ hls string }

func (s fixedSite) FetchStream(context.Context, *internal.Req, string) (*site.StreamInfo, error) {
	return &site.StreamInfo{HLSURL: s.hls}, nil
}
func (fixedSite) FetchLastBroadcast(context.Context, *internal.Req, string) (int64, error) {
	return 0, nil
}

var chunkNum = regexp.MustCompile(`chunk_(\d+)\.ts`)

// A channel whose link loses video at 1080p is recorded again at 720p, stays there while the link is
// slow, and goes back to the quality that was asked for when the link is an ordinary one.
func TestChannelStepsDownWhenTheLinkLosesVideoAndBackUp(t *testing.T) {
	useJournal(t)
	defer chaturbate.FastStepForTest()()
	table := &[3]internal.LinkParams{
		{Level: 0, Timeout: 2 * time.Second, SegTimeout: 2 * time.Second, Attempts: 2, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 2 * time.Second, Parallel: 1},
		{Level: 1, Timeout: 2 * time.Second, SegTimeout: 3 * time.Second, Stall: time.Second, Attempts: 2, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 6 * time.Second, Parallel: 2},
		{Level: 2, Timeout: 2 * time.Second, SegTimeout: 4 * time.Second, Stall: time.Second, Attempts: 2, RetryDelay: 30 * time.Millisecond, PlaylistGrace: 10 * time.Second, Parallel: 3},
	}
	internal.ResetLinkForTest()
	defer internal.SetLinkForTest(1, table)()

	start := time.Now()
	var mu sync.Mutex
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[strings.Split(r.URL.Path, "/")[1]]++
		mu.Unlock()
		head := int(time.Since(start)/(300*time.Millisecond)) + 1
		switch {
		case strings.HasSuffix(r.URL.Path, "master.m3u8"):
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,NAME=\"1080p\"\nh1080/playlist.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2500000,RESOLUTION=1280x720,NAME=\"720p\"\nh720/playlist.m3u8\n")
		case strings.HasSuffix(r.URL.Path, ".m3u8"):
			first := max(1, head-20)
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
			for n := first; n <= head; n++ {
				fmt.Fprintf(w, "#EXTINF:0.3,\nchunk_%d.ts\n", n)
			}
		default:
			n, _ := strconv.Atoi(chunkNum.FindStringSubmatch(r.URL.Path)[1])
			if strings.HasPrefix(r.URL.Path, "/h1080/") && n%2 == 0 {
				http.Error(w, "bad gateway", http.StatusBadGateway) // the 1080p segments that the link cannot carry
				return
			}
			fmt.Fprint(w, strings.Repeat("x", 2000))
		}
	}))
	defer srv.Close()

	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	t.Cleanup(func() { ch.waitForFinalizations(); ch.WaitBackground() }) // before the globals are restored
	server.Config.FinalizeMode = "none"
	ch.Config.Pattern = filepath.Join(t.TempDir(), "{{.Username}}_{{.Sequence}}")
	ch.Config.Resolution, ch.Config.Framerate = 1080, 30
	ch.monitorRunID = 1
	s := fixedSite{srv.URL + "/master.m3u8"}
	record := func(d time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return ch.RecordStream(ctx, 1, s, internal.NewReq())
	}
	count := func(k string) int { mu.Lock(); defer mu.Unlock(); return asked[k] }

	if err := record(15 * time.Second); !errors.Is(err, chaturbate.ErrLinkTooSlow) {
		t.Fatalf("at 1080p the recording should end asking for a lower quality, ended with %v", err)
	}
	if c := ch.linkCap.Load(); c != 720 {
		t.Fatalf("the channel should be limited to 720p, it is %d", c)
	}

	before := count("h720")
	if err := record(2 * time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("at 720p the recording goes on, ended with %v", err)
	}
	if count("h720") == before {
		t.Fatal("the second recording did not ask for 720p")
	}

	// the link is an ordinary one for long: the quality asked for
	internal.SetLinkForTest(0, table)
	before = count("h1080")
	if err := record(2500 * time.Millisecond); err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, chaturbate.ErrLinkRecovered) {
		t.Fatalf("ended with %v", err)
	}
	if ch.linkCap.Load() != 0 || count("h1080") == before {
		t.Fatalf("back at the quality asked for: cap %d, 1080p requests %d -> %d", ch.linkCap.Load(), before, count("h1080"))
	}
}

func (f *fakeUI) ResetCFBlock(string) {}
