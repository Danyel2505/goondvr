package chaturbate

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avast/retry-go/v4"

	"github.com/HeapOfChaos/goondvr/internal"
)

// Downloading the segments of a playlist on a link that is slow or that cuts.
//
// On an ordinary link (internal.Link level 0) everything here does what the watchers always did: one
// download after another, three attempts, nothing in parallel. The differences are the ones that
// lose no video: a segment that failed because of the network is asked again at the next poll
// (while the server still lists it) instead of being forgotten, what was downloaded behind it is
// kept until it can be written in order, and a cut of the network does not close the recording
// until it has lasted longer than the link's patience.

// holdMax is how long a segment that cannot be downloaded is waited for. The server stops listing a
// segment after a few seconds, so this only matters for a segment that fails for another reason.
var holdMax = 45 * time.Second // a variable only so that tests can shorten it

// behindBy is how much video waiting in the playlist, once the recording has started, means that the
// watcher is not keeping up (an ordinary poll finds one segment, perhaps two).
var behindBy = 6.0 // seconds of video; a variable only so that tests can lower it

// behind tells the link that the watcher is falling behind, when it is.
func behind(started bool, seconds float64) {
	if started && seconds >= behindBy {
		internal.LinkBehind()
	}
}

// getSeg downloads a segment with the attempts and waits of the level of the link. A segment that is
// not on the server any more (404) is not asked again.
func getSeg(ctx context.Context, client *internal.Req, url string) ([]byte, error) {
	p := internal.Link()
	return retry.DoWithData(
		func() ([]byte, error) { return fetchSegment(ctx, client, url) },
		retry.Context(ctx),
		retry.Attempts(uint(p.Attempts)),
		retry.Delay(p.RetryDelay),
		retry.DelayType(retry.FixedDelay),
		retry.RetryIf(func(err error) bool { return !errors.Is(err, internal.ErrNotFound) }),
	)
}

// getInit is getSeg for the init segment of a track (a small file that is never in the pool).
func getInit(ctx context.Context, client *internal.Req, url string) ([]byte, error) {
	p := internal.Link()
	return retry.DoWithData(
		func() ([]byte, error) { return client.GetBytes(ctx, url) },
		retry.Context(ctx),
		retry.Attempts(uint(p.Attempts)),
		retry.Delay(p.RetryDelay),
		retry.DelayType(retry.FixedDelay),
		retry.RetryIf(func(err error) bool { return !errors.Is(err, internal.ErrNotFound) }),
	)
}

type segState int

const (
	segOK   segState = iota // downloaded
	segGone                 // not on the server any more: lost
	segWait                 // not downloaded (it failed, or an earlier one did): ask again at the next poll
)

type segResult struct {
	b   []byte
	err error
}

// segFetcher downloads the segments that a poll of the playlist shows, up to Link().Parallel at a
// time, and keeps what it got until the watcher has written it: a segment that comes after one that
// failed is neither lost nor asked for again.
type segFetcher struct {
	client *internal.Req
	got    map[string]segResult
	st     *recStats // what was downloaded and how fast (nil: not measured)
}

func newSegFetcher(c *internal.Req) *segFetcher {
	return &segFetcher{client: c, got: map[string]segResult{}}
}

// keepOnly forgets what is not in the playlist any more.
func (f *segFetcher) keepOnly(urls []string) {
	live := make(map[string]bool, len(urls))
	for _, u := range urls {
		live[u] = true
	}
	for u := range f.got {
		if !live[u] {
			delete(f.got, u)
		}
	}
}

// load downloads the urls that are not downloaded yet. After the first one that fails because of
// the network nothing new is started: it would only wait for a link that is down.
func (f *segFetcher) load(ctx context.Context, urls []string) {
	var todo []string
	for _, u := range urls {
		if r, ok := f.got[u]; ok && (r.err == nil || errors.Is(r.err, internal.ErrNotFound)) {
			continue
		}
		delete(f.got, u)
		todo = append(todo, u)
	}
	if len(todo) == 0 {
		return
	}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed atomic.Bool
		sem    = make(chan struct{}, internal.Link().Parallel)
	)
	for _, u := range todo {
		sem <- struct{}{}
		if failed.Load() || ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			defer func() { <-sem }()
			t0 := time.Now()
			b, err := getSeg(ctx, f.client, u)
			if err != nil && !errors.Is(err, internal.ErrNotFound) {
				failed.Store(true)
			}
			if err == nil && f.st != nil {
				f.st.fetched(len(b), time.Since(t0))
			}
			mu.Lock()
			f.got[u] = segResult{b, err}
			mu.Unlock()
		}(u)
	}
	wg.Wait()
}

// get says what is known of a segment.
func (f *segFetcher) get(u string) ([]byte, segState) {
	r, ok := f.got[u]
	switch {
	case !ok:
		return nil, segWait
	case r.err == nil:
		return r.b, segOK
	case errors.Is(r.err, internal.ErrNotFound):
		return nil, segGone
	}
	return nil, segWait
}

func (f *segFetcher) drop(u string) { delete(f.got, u) }

// holder tells how long the same segment has been waited for.
type holder struct {
	url   string
	since time.Time
}

// wait says whether the segment is still worth waiting for.
func (h *holder) wait(url string) bool {
	if h.url != url {
		h.url, h.since = url, time.Now()
	}
	return time.Since(h.since) < holdMax
}

// networkErr says whether a failed request failed because of the network and not because of
// something the server answered (that does not pass by waiting).
func networkErr(err error) bool {
	return !errors.Is(err, internal.ErrNotFound) && !errors.Is(err, internal.ErrPrivateStream) &&
		!errors.Is(err, internal.ErrCloudflareBlocked) && !errors.Is(err, internal.ErrAgeVerification)
}

// pollFails counts the polls of the playlist that fail one after another. Five failures close the
// recording when the server answered something that does not pass; when it is the network, the
// recording waits as long as the link's patience (8 s on an ordinary link) so that a cut of a few
// seconds does not close the file and start another.
type pollFails struct {
	n     int
	since time.Time
	told  bool
}

func (f *pollFails) bad(p *Playlist, err error, network bool) bool {
	if f.n == 0 {
		f.since = time.Now()
	}
	f.n++
	if f.n < 5 {
		return false
	}
	if !network {
		return true
	}
	grace := internal.Link().PlaylistGrace
	if !f.told {
		f.told = true
		p.say("the connection to the video server is failing (%s): waiting up to %s for it to come back", errBrief(err), grace.Round(time.Second))
	}
	return time.Since(f.since) >= grace
}

func (f *pollFails) ok(p *Playlist) {
	if f.told {
		p.say("the connection to the video server is back after %s", time.Since(f.since).Round(time.Second))
	}
	f.n, f.told = 0, false
}

// errBrief is the last words of an error, enough to see what kind of failure it is.
func errBrief(err error) string {
	s := err.Error()
	if len(s) > 90 {
		s = s[len(s)-90:]
	}
	return s
}

// say sends a sentence to the log of the channel that records this playlist (nothing when none listens).
func (p *Playlist) say(format string, a ...any) {
	if p.Say != nil {
		p.Say(format, a...)
	}
}

// getBoth downloads the video and the audio playlists, at the same time when the link is slow: two
// round trips of 600 ms one after the other were already a good part of a segment.
func getBoth(ctx context.Context, client *internal.Req, vurl, aurl string) (v, a string, verr, aerr error) {
	if internal.Link().Parallel < 2 {
		if v, verr = client.Get(ctx, vurl); verr != nil {
			return
		}
		a, aerr = client.Get(ctx, aurl)
		return
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a, aerr = client.Get(ctx, aurl)
	}()
	v, verr = client.Get(ctx, vurl)
	wg.Wait()
	return
}
