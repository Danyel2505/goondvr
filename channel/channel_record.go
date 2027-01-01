package channel

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/HeapOfChaos/goondvr/chaturbate"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/notifier"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/HeapOfChaos/goondvr/site"
	"github.com/HeapOfChaos/goondvr/stripchat"
	"github.com/avast/retry-go/v4"
)

// resolveSite returns the site.Site implementation for the given site name.
// An empty or unrecognised name defaults to Chaturbate.
func resolveSite(siteName string) site.Site {
	switch siteName {
	case "stripchat":
		return stripchat.New()
	default:
		return chaturbate.New()
	}
}

// ResolveSite returns the site.Site implementation for the given site name.
func ResolveSite(siteName string) site.Site { return resolveSite(siteName) }

// Monitor starts monitoring the channel for live streams and records them.
func (ch *Channel) Monitor(runID uint64) {
	defer ch.finishMonitor()

	// Context of this run, created when the run was started: Pause/Stop cancel
	// it, and every network call below honours it.
	ctx := ch.runContext()
	justAdded := ch.urgentFirst.Swap(false)
	if justAdded {
		ctx = internal.UrgentFor(ctx, 3) // last broadcast, stream, and one more if the site asks twice
	}

	s := resolveSite(ch.Config.Site)
	req := internal.NewReq()
	ch.Info("starting to record `%s`", ch.Config.Username)
	if ch.setCheck(checkPending) { // resumed: it is looked at again
		ch.UpdateNow()
	}

	// Seed total disk usage in the background so the UI shows it immediately.
	ch.scanAsync()

	// Seed StreamedAt from the site API if we haven't seen this channel stream yet. It is only a
	// date for the card, so it goes after the first look at the channel (see pipeline below):
	// asked first, it doubled the wait of every new channel in the line at start-up.
	ch.stateMu.RLock()
	needStreamedAt := ch.StreamedAt == 0
	ch.stateMu.RUnlock()

	// offlineSince is when the current run of "offline" answers began (see offlineWait).
	var offlineSince time.Time

	var err error
	for {
		if err = ctx.Err(); err != nil {
			break
		}

		pipeline := func() error {
			err := ch.RecordStream(ctx, runID, s, req)
			if err == nil {
				offlineSince = time.Time{} // it was recorded: the next "offline" starts a new run
			}
			if needStreamedAt {
				needStreamedAt = false
				go ch.seedStreamedAt(ctx, s, req, justAdded)
			}
			return err
		}
		// isExpectedOffline returns true for errors where the full interval delay is appropriate.
		// Transient errors (502, decode errors, network hiccups) should retry quickly.
		isExpectedOffline := func(err error) bool {
			return errors.Is(err, internal.ErrChannelOffline) ||
				errors.Is(err, internal.ErrPrivateStream) ||
				errors.Is(err, internal.ErrHiddenStream) ||
				errors.Is(err, internal.ErrAgeVerification) ||
				errors.Is(err, internal.ErrCloudflareBlocked) ||
				errors.Is(err, internal.ErrChannelNotFound) ||
				errors.Is(err, internal.ErrRoomPasswordRequired)
		}
		firstAnswer := true // the first "not on air" answer after the channel was started or resumed is explained in the log
		onRetry := func(_ uint, err error) {
			refused := errors.Is(err, internal.ErrForbidden)  // a 403 also matches ErrPrivateStream, but it is not a private show
			video := errors.Is(err, internal.ErrVideoRefused) // the 403 came from the video server, to which no cookie is sent
			explain := ""
			if d := internal.Detail(err); d != "" && firstAnswer {
				explain = " [the site answered: " + d + "]"
				if !video && (errors.Is(err, internal.ErrPrivateStream) || errors.Is(err, internal.ErrHiddenStream) || errors.Is(err, internal.ErrChannelOffline)) && server.Config.Cookies == "" {
					explain += " [no cookies are set: the site sees an anonymous visitor, which can differ from your browser; Settings > Cookies]"
				}
			}
			if refused || errors.Is(err, internal.ErrChannelOffline) || errors.Is(err, internal.ErrPrivateStream) || errors.Is(err, internal.ErrHiddenStream) || errors.Is(err, internal.ErrChannelNotFound) {
				firstAnswer = false
			}
			// The site said the channel is not broadcasting in public (a hidden or
			// private show cannot be recorded either): it is no longer "available".
			// Cancellation (pause) and transient errors say nothing about it.
			if !refused && (errors.Is(err, internal.ErrChannelOffline) ||
				errors.Is(err, internal.ErrPrivateStream) ||
				errors.Is(err, internal.ErrHiddenStream) ||
				errors.Is(err, internal.ErrRoomPasswordRequired)) {
				ch.setAvailable(false)
			}
			if c, ok := checkFromError(err); ok {
				if c == checkNotFound {
					ch.setCheckNote(internal.Detail(err))
				}
				ch.setCheck(c) // published by the update below
			}
			ch.UpdateOnlineStatus(false)
			if errors.Is(err, internal.ErrNotFound) {
				ch.NoteNotFound() // a renamed account looks like this: manager/rename.go asks the site
			}

			// Reset CF block count whenever a non-CF response is received.
			if !errors.Is(err, internal.ErrCloudflareBlocked) && ch.CFBlockCount > 0 {
				ch.CFBlockCount = 0
				server.Manager.ResetCFBlock(ch.Config.Username)
				notifier.Default.ResetCooldown(fmt.Sprintf(notifier.KeyCFChannel, ch.Config.Username))
			}

			if errors.Is(err, internal.ErrChannelOffline) {
				if offlineSince.IsZero() {
					offlineSince = time.Now()
				}
			} else if isExpectedOffline(err) {
				offlineSince = time.Time{} // private, hidden...: not the same run of "offline" any more
			}

			if errors.Is(err, internal.ErrChannelOffline) {
				if wait := ch.offlineWait(time.Duration(server.Config.Interval)*time.Minute, offlineSince); wait < time.Minute {
					ch.Info("channel is offline, try again in %d s%s", int(wait/time.Second), explain)
				} else {
					ch.Info("channel is offline, try again in %d min(s)%s", int(wait/time.Minute), explain)
				}
			} else if video {
				ch.Info("the video server refused the playlist (HTTP 403) although the site says the channel is on the air: it is not a private show. Chaturbate's video servers refuse programs that are not a browser (other tools report the same); cookies, User-Agent and IPv4/IPv6 do not change it. The log file keeps the evidence. Trying again in %d min(s)%s", server.Config.Interval, explain)
			} else if refused && videoSessionLost(internal.Detail(err)) {
				ch.Info("the video server dropped the stream session (%s): the broadcaster restarted or the server is unstable; it is not a private show or a cookie problem. Trying again in %d min(s)", videoAnswer(internal.Detail(err)), server.Config.Interval)
			} else if refused && strings.Contains(internal.Detail(err), viewerRestricted) {
				ch.Info("the video server says this viewer may not watch the stream (%s): the broadcaster or the site limits who can; it is not a private show, and cookies or the User-Agent do not change it. It may pass; trying again in %d min(s)", viewerRestricted, server.Config.Interval)
			} else if refused {
				ch.Info("the site refused the request (HTTP 403), it is not a private show: try cookies and the browser's User-Agent (Settings > Cookies), trying again in %d min(s)%s", server.Config.Interval, explain)
			} else if errors.Is(err, internal.ErrPrivateStream) {
				ch.Info("channel is in a private show, try again in %d min(s)%s", server.Config.Interval, explain)
			} else if errors.Is(err, internal.ErrHiddenStream) {
				ch.Info("channel is hidden, try again in %d min(s)%s", server.Config.Interval, explain)
			} else if errors.Is(err, internal.ErrChannelNotFound) {
				ch.Info("channel not found on the site (deleted, banned or renamed?), looking again in %d min(s)%s", int(notFoundDelay(time.Duration(server.Config.Interval)*time.Minute)/time.Minute), explain)
			} else if errors.Is(err, internal.ErrCloudflareBlocked) {
				ch.CFBlockCount++
				cfThresh := server.Config.CFChannelThreshold
				if cfThresh <= 0 {
					cfThresh = 5
				}
				if ch.CFBlockCount >= cfThresh {
					notifier.Notify(
						fmt.Sprintf(notifier.KeyCFChannel, ch.Config.Username),
						"⚠️ Cloudflare Block",
						fmt.Sprintf("`%s` has been blocked by Cloudflare %d times consecutively", ch.Config.Username, ch.CFBlockCount),
					)
				}
				server.Manager.ReportCFBlock(ch.Config.Username)
				ch.Info("channel was blocked by Cloudflare; try with `-cookies` and `-user-agent`? trying again in about %s", cfRetryDelay(ch.CFBlockCount, time.Duration(server.Config.Interval)*time.Minute).Round(time.Second))
			} else if errors.Is(err, internal.ErrAgeVerification) {
				ch.Info("age verification required; pass cookies with `-cookies` to authenticate, try again in %d min(s)", server.Config.Interval)
			} else if errors.Is(err, internal.ErrRoomPasswordRequired) {
				ch.Info("room requires a password (the site says so), it cannot be recorded; looking again in %d min(s)", int(notFoundDelay(time.Duration(server.Config.Interval)*time.Minute)/time.Minute))
			} else if errors.Is(err, context.Canceled) || errors.Is(err, chaturbate.ErrLinkTooSlow) || errors.Is(err, chaturbate.ErrLinkRecovered) {
				// ... (the two last were told in RecordStream: the recording starts again at once)
			} else {
				ch.Error("on retry: %s: retrying in 10s", err.Error())
			}
		}
		delayFn := func(_ uint, err error, _ *retry.Config) time.Duration {
			if errors.Is(err, chaturbate.ErrLinkTooSlow) || errors.Is(err, chaturbate.ErrLinkRecovered) {
				return time.Second // not an error of the channel: it is recorded again in another quality
			}
			if errors.Is(err, internal.ErrCloudflareBlocked) {
				// This channel tries again on its own, sooner than a whole interval, and
				// ever less often while the block lasts; the others are not held back.
				d := cfRetryDelay(ch.CFBlockCount, time.Duration(server.Config.Interval)*time.Minute)
				return d - d/5 + time.Duration(rand.Int63n(int64(d/5)*2+1)) // ±20 %
			}
			if isExpectedOffline(err) {
				base := time.Duration(server.Config.Interval) * time.Minute
				if errors.Is(err, internal.ErrChannelNotFound) || errors.Is(err, internal.ErrRoomPasswordRequired) {
					base = notFoundDelay(base) // neither changes in a minute: do not take the place of the channels that may be on the air
				} else if errors.Is(err, internal.ErrChannelOffline) {
					base = ch.offlineWait(base, offlineSince)
				}
				jitter := time.Duration(rand.Int63n(int64(base/5))) - base/10 // ±10% of interval
				return base + jitter
			}
			// Transient error (502, decode failure, network hiccup) - recover quickly
			return 10 * time.Second
		}
		if err = retry.Do(
			pipeline,
			retry.Context(ctx),
			retry.Attempts(0),
			retry.DelayType(delayFn),
			retry.OnRetry(onRetry),
		); err != nil {
			break
		}
	}

	// Always cleanup when monitor exits, regardless of error
	if err := ch.Cleanup(); err != nil {
		ch.Error("cleanup on monitor exit: %s", err.Error())
	}

	// Log error if it's not a context cancellation
	if err != nil && !errors.Is(err, context.Canceled) {
		ch.Error("record stream: %s", err.Error())
	}
}

// RecordStream records the stream of the channel using the provided site and HTTP client.
// It retrieves the stream information and starts watching the segments.
func (ch *Channel) RecordStream(ctx context.Context, runID uint64, s site.Site, req *internal.Req) error {
	ch.fileMu.Lock()
	ch.mp4InitSegment = nil
	ch.fileMu.Unlock()
	ch.detectClearSegments() // segments of an earlier stream do not belong to the new init segment

	look := ctx
	if ch.IsAvailable() { // on the air (or recording a moment ago): the wait in line is video that is lost
		look = internal.Soon(ctx)
	}
	streamInfo, err := s.FetchStream(look, req, ch.Config.Username)

	// Update static metadata whenever the site API returns it, even if the room
	// is currently offline/private/hidden.
	if streamInfo != nil {
		ch.noteRoomMeta(streamInfo.RoomTitle, streamInfo.Gender, streamInfo.SummaryCardImage)
	}

	if err != nil {
		return fmt.Errorf("get stream: %w", err)
	}
	if streamInfo == nil {
		// Site returned nil, nil — channel is offline.
		return fmt.Errorf("get stream: %w", internal.ErrChannelOffline)
	}

	ch.stateMu.Lock()
	ch.StreamedAt = time.Now().Unix()
	ch.Config.StreamedAt = ch.StreamedAt
	ch.NumViewers = streamInfo.NumViewers
	ch.stateMu.Unlock()
	server.Manager.SaveConfigSoon()
	ch.Sequence = 0
	if ch.setLiveThumbURL(streamInfo.LiveThumbURL) {
		ch.UpdateThumb()
	}

	set := ch.Settings()
	stepDown := !server.Config.KeepQuality && ch.Config.Site != "stripchat"
	res := set.Resolution
	if c := int(ch.linkCap.Load()); c > 0 {
		if internal.Link().Level == 0 || !stepDown {
			ch.linkCap.Store(0) // the link is an ordinary one again (or the user does not want it): the quality asked for
		} else if c < res {
			res = c
		}
	}
	playlist, err := chaturbate.FetchPlaylist(ctx, streamInfo.HLSURL, res, set.Framerate, streamInfo.CDNReferer, streamInfo.MouflonPDKey)
	if err != nil {
		if errors.Is(err, internal.ErrForbidden) {
			// The site says the channel is on the air and its video server says 403: a private show would not have an address.
			return fmt.Errorf("get playlist: %w: %w", internal.ErrVideoRefused, err)
		}
		return fmt.Errorf("get playlist: %w", err)
	}

	playlist.Say = ch.Info // what happens to the connection while it records goes to the log of the channel
	playlist.StepDown = stepDown
	playlist.Capped = playlist.Resolution < set.Resolution
	ch.FileExt = playlist.FileExt
	if err := ch.NextFile(playlist.FileExt); err != nil {
		return fmt.Errorf("next file: %w", err)
	}

	// Ensure file is cleaned up when this function exits in any case
	defer func() {
		if err := ch.Cleanup(); err != nil {
			ch.Error("cleanup on record stream exit: %s", err.Error())
		}
	}()

	ch.UpdateOnlineStatus(true) // Update online status after playlist is OK

	// Reset CF state on successful stream start.
	ch.CFBlockCount = 0
	notifier.Default.ResetCooldown(fmt.Sprintf(notifier.KeyCFChannel, ch.Config.Username))
	server.Manager.ResetCFBlock(ch.Config.Username)
	// Notify stream online if enabled.
	if server.Config.NotifyStreamOnline {
		title := fmt.Sprintf("📡 %s is live!", ch.Config.Username)
		ch.stateMu.RLock()
		body := ch.RoomTitle
		ch.stateMu.RUnlock()
		if body == "" {
			body = ch.Config.Username
		}
		notifier.Notify(fmt.Sprintf(notifier.KeyStreamOnline, ch.Config.Username), title, body)
	}

	streamType := "HLS"
	if playlist.FileExt == ".mp4" {
		if playlist.AudioPlaylistURL != "" {
			streamType = "LL-HLS (video+audio)"
		} else if playlist.MouflonPDKey != "" {
			streamType = "HLS (fMP4)"
		} else {
			streamType = "LL-HLS (video only)"
		}
	}
	ch.Info("stream type: %s, resolution %dp (target: %dp), framerate %dfps (target: %dfps)", streamType, playlist.Resolution, set.Resolution, playlist.Framerate, set.Framerate)

	err = playlist.WatchSegments(ctx, func(b []byte, duration float64) error {
		return ch.handleSegmentForMonitor(runID, b, duration)
	})
	switch {
	case errors.Is(err, chaturbate.ErrLinkTooSlow):
		ch.linkCap.Store(int32(playlist.Lower))
		ch.Info("the connection loses too much video at %dp: recording again at %dp in a new file (it goes back up after 5 min of normal connection)", playlist.Resolution, playlist.Lower)
		internal.Note("lower", ch.Config.Site, ch.Config.Username, strconv.Itoa(playlist.Lower))
	case errors.Is(err, chaturbate.ErrLinkRecovered):
		ch.linkCap.Store(0)
		ch.Info("the connection is back to normal: recording again at the chosen quality (%dp) in a new file", set.Resolution)
		internal.Note("higher", ch.Config.Site, ch.Config.Username, "")
	}
	return err
}

// handleSegmentForMonitor processes and writes segment data for a specific
// monitor run, ignoring stale late-arriving segments from older runs.
func (ch *Channel) handleSegmentForMonitor(runID uint64, b []byte, duration float64) error {
	ch.fileMu.Lock()
	ch.monitorMu.Lock()
	isPaused := ch.Config.IsPaused
	isCurrentRun := ch.monitorRunID == runID
	ch.monitorMu.Unlock()

	if isPaused || !isCurrentRun {
		ch.fileMu.Unlock()
		return retry.Unrecoverable(internal.ErrPaused)
	}

	if ch.File == nil {
		ch.fileMu.Unlock()
		return fmt.Errorf("write file: no active file")
	}

	if isMP4InitSegment(b) {
		if normalized, err := chaturbate.NormalizeFragmentedInitForRecording(b); err == nil {
			b = normalized
		} else if server.Config.Debug {
			ch.Verbose("mp4 init normalization skipped: %v", err)
		}
		ch.mp4InitSegment = append(ch.mp4InitSegment[:0], b...)
		ch.fileMu.Unlock()
		return nil
	}
	// A requested cut closes the file in progress before this segment (the init segment is
	// written below, as for any new file); a file that is still empty has nothing to cut.
	var cutFilename string
	if ch.cutNow.Swap(false) && ch.Filesize > 0 {
		name, err := ch.rotateLocked()
		if err != nil {
			ch.fileMu.Unlock()
			return err
		}
		cutFilename = name
	}
	if ch.FileExt == ".mp4" && ch.Filesize == 0 && !isMP4InitSegment(b) && len(ch.mp4InitSegment) > 0 {
		n, err := ch.File.Write(ch.mp4InitSegment)
		if err != nil {
			ch.fileMu.Unlock()
			return fmt.Errorf("write mp4 init segment: %w", err)
		}
		ch.Filesize += n
		internal.AddRecorded(n)
	}

	n, err := ch.File.Write(b)
	if err != nil {
		ch.fileMu.Unlock()
		return fmt.Errorf("write file: %w", err)
	}

	ch.Filesize += n
	internal.AddRecorded(n)
	ch.Duration += duration
	ch.detectKeep(b, ch.Duration-duration)
	formattedDuration := internal.FormatDuration(ch.Duration)
	formattedFilesize := internal.FormatFilesize(ch.Filesize)
	shouldSwitch := ch.shouldSwitchFileLocked()

	var newFilename string
	if shouldSwitch {
		name, err := ch.rotateLocked()
		if err != nil {
			ch.fileMu.Unlock()
			return err
		}
		newFilename = name
	}
	ch.fileMu.Unlock()

	if cutFilename != "" {
		ch.Info("recording method changed, new file created: %s", cutFilename)
	}

	ch.Verbose("duration: %s, filesize: %s", formattedDuration, formattedFilesize)

	// Send an SSE update to update the view
	ch.Update()

	if newFilename != "" {
		ch.Info("max filesize or duration exceeded, new file created: %s", newFilename)
		return nil
	}
	return nil
}

// metaSaveEvery is the shortest time between two writes of the whole channel list that happen only
// because a title, gender or picture changed: with hundreds of channels each change would rewrite
// ~200 KB for a text that is asked again at the next check anyway. Any other save, and the
// shutdown, still writes the current values.
// shortcut: leading edge only (a change inside the window waits for the next save), upgrade if the cached text must survive a power cut.
var metaSaveEvery = 30 * time.Minute

var metaSavedAt atomic.Int64 // unix nanoseconds of the last save asked for by noteRoomMeta

func metaSaveDue() bool {
	now := time.Now().UnixNano()
	last := metaSavedAt.Load()
	return now-last >= int64(metaSaveEvery) && metaSavedAt.CompareAndSwap(last, now)
}

// noteRoomMeta keeps what the site says about the room (title, gender, profile picture) and
// redraws the card if something changed. Empty values mean "not told" and change nothing.
func (ch *Channel) noteRoomMeta(title, gender, card string) {
	changed, thumbChanged := false, false
	ch.stateMu.Lock()
	if title != "" && title != ch.RoomTitle {
		ch.RoomTitle = title
		ch.Config.RoomTitle = title
		changed = true
	}
	if gender != "" && gender != ch.Gender {
		ch.Gender = gender
		ch.Config.Gender = gender
		changed = true
	}
	if card != "" && card != ch.SummaryCardImage {
		ch.SummaryCardImage = card
		ch.Config.SummaryCardImage = card
		changed = true
		thumbChanged = true
	}
	ch.stateMu.Unlock()
	if changed {
		if metaSaveDue() {
			server.Manager.SaveConfigSoon()
		}
		if thumbChanged {
			ch.UpdateThumb()
		}
		ch.UpdateNow()
	}
}

// quickLookWindow and quickLookEvery: a channel that was on the air a moment ago has most likely
// dropped for a moment (the broadcaster reconnects, a pause), so for these minutes it asks again
// every few seconds instead of every interval; half of the returns seen in a day's log came
// within three minutes, and each second waited is video lost.
const (
	quickLookWindow     = 3 * time.Minute
	quickLookEvery      = 15 * time.Second
	quickLookEpisodeGap = 10 * time.Minute // a channel that drops again and again gets them once per this
)

// quickLookAllowed says whether the quick looks after the broadcast that ended at seen may go on. The
// first call after a broadcast starts them, unless the channel had a set less than quickLookEpisodeGap
// ago: a channel that comes and goes every couple of minutes (the video servers failing) would
// otherwise ask four times a minute and take the line from the others.
func (ch *Channel) quickLookAllowed(seen time.Time) bool {
	ch.stateMu.Lock()
	defer ch.stateMu.Unlock()
	if ch.quickFor == seen.Unix() {
		return true
	}
	if time.Since(ch.quickAt) < quickLookEpisodeGap {
		return false
	}
	ch.quickFor, ch.quickAt = seen.Unix(), time.Now()
	return true
}

// offlineDelay is how long a channel that answers "offline" waits before asking again: a few
// seconds right after it was on the air (quickLookWindow), then one interval, two once it has been
// off the air for 20 minutes, three after two hours. Every channel asks the same site through one
// line (about 16 requests a minute); a night with a dozen channels left resumed after their
// broadcast took half of it, and the probes of the paused ones fell to a third.
// offlineFor counts from the last broadcast or from when the channel began asking, sinceSeen only
// from the last broadcast.
func offlineDelay(interval, offlineFor, sinceSeen time.Duration) time.Duration {
	switch {
	case sinceSeen < quickLookWindow && interval > quickLookEvery:
		return quickLookEvery
	case offlineFor >= 2*time.Hour:
		return 3 * interval
	case offlineFor >= 20*time.Minute:
		return 2 * interval
	}
	return interval
}

// offlineWait is offlineDelay for this channel: how long it has been off the air counts from the
// last broadcast or from offlineSince (when it began asking), whichever is later.
func (ch *Channel) offlineWait(interval time.Duration, offlineSince time.Time) time.Duration {
	seen := ch.lastSeenAt()
	since := offlineSince
	if seen.After(since) {
		since = seen
	}
	var offFor time.Duration
	if !since.IsZero() {
		offFor = time.Since(since)
	}
	sinceSeen := time.Duration(1 << 62) // never seen on the air
	if !seen.IsZero() {
		sinceSeen = time.Since(seen)
	}
	if sinceSeen < quickLookWindow && !ch.quickLookAllowed(seen) {
		sinceSeen = quickLookWindow // no quick looks this time
	}
	return offlineDelay(interval, offFor, sinceSeen)
}

// lastSeenAt is when the channel was last on the air (zero = never seen).
func (ch *Channel) lastSeenAt() time.Time {
	ch.stateMu.RLock()
	defer ch.stateMu.RUnlock()
	if ch.LastSeen == 0 {
		return time.Time{}
	}
	return time.Unix(ch.LastSeen, 0)
}

// notFoundDelay is how long a channel the site does not know waits to be looked for again: a
// deleted account rarely comes back, so it is not asked every interval (a renamed one is found
// by the rename check, which does not depend on this).
func notFoundDelay(interval time.Duration) time.Duration {
	if interval < 5*time.Minute {
		return 5 * time.Minute
	}
	return interval
}

// seedStreamedAt asks the site when the channel last broadcast, for the "last seen" of its card.
// Unless the channel has just been added, it waits a minute or two so that, when hundreds of
// channels start together, these requests do not take the place of the first checks.
func (ch *Channel) seedStreamedAt(ctx context.Context, s site.Site, req *internal.Req, now bool) {
	if !now {
		select {
		case <-time.After(time.Minute + time.Duration(rand.Int63n(int64(2*time.Minute)))):
		case <-ctx.Done():
			return
		}
	}
	ts, err := s.FetchLastBroadcast(ctx, req, ch.Config.Username)
	if err != nil || ts <= 0 {
		return
	}
	ch.stateMu.Lock()
	ch.StreamedAt = ts
	ch.Config.StreamedAt = ts
	ch.stateMu.Unlock()
	server.Manager.SaveConfigSoon()
	ch.UpdateNow()
}

// cfRetryDelay is how long a channel waits to ask again after its nth Cloudflare block in a
// row: 30 s, then twice as long each time, never more than the interval between checks.
func cfRetryDelay(n int, interval time.Duration) time.Duration {
	d := 30 * time.Second
	for i := 1; i < n && d < interval; i++ {
		d *= 2
	}
	return min(d, max(interval, 30*time.Second))
}

// The video servers answer a stream they no longer have with a short text, "w3: session_missed" and the like.
var sessionLost = []string{"w3: session_missed", "w3: stream_missed", "w3: cache_closed", "w3: cache_expired"}

// videoSessionLost tells whether the detail of a 403 says that the server lost the stream session.
func videoSessionLost(detail string) bool { return videoAnswer(detail) != "" }

// videoAnswer is the text the video server gave ("" if it was none of sessionLost).
func videoAnswer(detail string) string { return answerIn(detail, sessionLost) }

func answerIn(detail string, words []string) string {
	for _, w := range words {
		if strings.Contains(detail, w) {
			return w
		}
	}
	return ""
}

// viewerRestricted is what the video server answers to a viewer it will not serve: the broadcaster or the
// site limits who may watch. It comes and goes for some channels, so they are asked again as usual.
const viewerRestricted = "w3: viewer_restricted"
