package manager

import (
	"context"
	"errors"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/HeapOfChaos/goondvr/site"
)

// Presence engine: keeps the "on air" mark of every channel that is not being
// recorded up to date, so that the web UI can show (and move to the top) the
// channels that are broadcasting. It runs for the life of the process and does
// not need a browser: whatever opens the page later finds the marks ready.
//
// Two methods, the second one takes over when the first fails:
//
//  1. The list of rooms on the air (site.OnlineListSource), the way siren
//     (github.com/bcmk/siren) does it: one sweep (a few requests) says which of
//     ALL the channels are on the air, plus viewers and tags. It is tried first
//     every presenceInterval. A failure (blocked, refused, broken answer, not
//     configured) backs off (doubling, up to listMaxBackoff) and is not
//     reported as a channel problem.
//  2. The per-channel check (site.AvailabilitySource): one light request per
//     paused channel, a few at a time, paced so that a full round takes about
//     probeCycle (never faster than probeMinSpacing between two requests); the
//     first round is quicker so that the list settles soon. It is used for the
//     sites whose list is not healthy and to double-check a channel that the
//     list stopped reporting.
//
// Both avoid the browser fallback, and stay silent for a while after any channel
// was blocked by Cloudflare (more requests would only make it worse).
//
// (Variables only so that tests can shorten them.)
var (
	presenceDefaultInterval = 30 * time.Second
	presenceMinInterval     = 20 * time.Second
	listTimeout             = 90 * time.Second
	listFirstBackoff        = time.Minute
	listMaxBackoff          = 10 * time.Minute
	listUnconfiguredRecheck = 30 * time.Second

	probeCycle        = 60 * time.Second
	probeIdleFactor   = 4                       // a paused channel that is not set to record by itself is probed this many times less often than one that is
	probeLiveCycle    = 3 * time.Minute         // a paused channel that is shown as on the air (not set to record by itself): its mark is what somebody is looking at
	probeMinSpacing   = 1500 * time.Millisecond // between two batches of probeWorkers: 2 requests a second at most, half of what the pacer lets through
	probeMaxSpacing   = 6 * time.Second
	probeFirstSpacing = 150 * time.Millisecond // between channels never probed yet
	probeWorkers      = 3
	probeMaxBlock     = 10 * time.Minute

	presenceIdlePoll = 5 * time.Second // how often it looks for work when idle
)

// presenceCFQuiet is how long a Cloudflare block reported by a channel counts as recent.
const presenceCFQuiet = 2 * time.Minute

// listState is what the engine knows about the list of one site.
type listState struct {
	next         time.Time // when the next sweep is due
	backoff      time.Duration
	lastOK       time.Time
	unconfigured bool
	lastErr      string
}

type presenceEngine struct {
	mu         sync.Mutex
	lists      map[string]*listState
	confirm    map[string]struct{} // ids of paused channels that the list stopped reporting: ask the site before believing it
	probeBlock time.Duration
	lastAnswer time.Time     // last time anything (list or probe) answered
	probing    bool          // some site is being served by the per-channel method
	kick       chan struct{} // wakes the loop up (a channel was added, settings were saved)
	seenSaved  time.Time     // last time the list was written only because an on-air mark moved (the "last seen" date)
	credit     [2]int        // how much each of the two shares (armed, the rest) is owed by chooseProbes; only probeRound touches it
}

// kickPresence makes the engine look at the channels right away.
func (m *Manager) kickPresence() {
	select {
	case m.presence.kick <- struct{}{}:
	default: // already pending (or no loop is running)
	}
}

func (e *presenceEngine) listFor(siteName string) *listState {
	if e.lists == nil {
		e.lists = map[string]*listState{}
	}
	ls := e.lists[siteName]
	if ls == nil {
		ls = &listState{}
		e.lists[siteName] = ls
	}
	return ls
}

// presenceInterval is the pause between two sweeps of a list.
func presenceInterval() time.Duration {
	if server.Config != nil && server.Config.PresenceInterval > 0 {
		if d := time.Duration(server.Config.PresenceInterval) * time.Second; d > presenceMinInterval {
			return d
		}
		return presenceMinInterval
	}
	return presenceDefaultInterval
}

// listHealthy reports whether the list of a site answered recently, so that the
// per-channel method is not needed.
func (ls *listState) healthy(interval time.Duration) bool {
	return !ls.unconfigured && !ls.lastOK.IsZero() && time.Since(ls.lastOK) < 3*interval+listTimeout
}

// ResetPresence makes the engine try its lists again right away (the settings
// that control them were saved).
func (m *Manager) ResetPresence() {
	e := &m.presence
	e.mu.Lock()
	for _, ls := range e.lists {
		ls.next = time.Time{}
		ls.backoff = 0
		ls.unconfigured = false
	}
	e.mu.Unlock()
	m.kickPresence()
}

// presenceLoop runs for the life of the process.
func (m *Manager) presenceLoop() {
	req := internal.NewReq()
	for {
		select {
		case <-time.After(m.presenceStep(req)):
		case <-m.presence.kick:
		}
	}
}

// presenceStep does what is due and returns how long to sleep. After the
// detection it lets the channels that record automatically react to it
// (auto.go).
func (m *Manager) presenceStep(req *internal.Req) time.Duration {
	wait := m.detectStep(req)
	m.diskGuard()
	m.noteLongRecordings()
	if m.autoStep() && wait > autoStartGap {
		wait = autoStartGap // some channels are waiting for their turn to start
	}
	return wait
}

// detectStep does the detection that is due and returns how long to sleep.
func (m *Manager) detectStep(req *internal.Req) time.Duration {
	if m.cloudflareBlockedRecently() {
		return presenceIdlePoll
	}
	interval := presenceInterval()
	e := &m.presence

	// What there is to watch: every channel, grouped by site.
	bySite := map[string][]*channel.Channel{}
	waiting := map[string]bool{} // sites with a channel that is not being recorded
	m.Channels.Range(func(_, v any) bool {
		ch := v.(*channel.Channel)
		s := ch.Config.Site
		bySite[s] = append(bySite[s], ch)
		if !ch.Online() {
			waiting[s] = true
		}
		return true
	})

	wait := presenceIdlePoll
	needProbe := map[string]bool{}
	anyProbe := false
	for s := range waiting {
		src, ok := channel.ResolveSite(s).(site.OnlineListSource)
		e.mu.Lock()
		ls := e.listFor(s)
		due := !time.Now().Before(ls.next)
		e.mu.Unlock()
		if ok && due {
			m.sweepList(src, s, bySite[s], req, interval)
		}
		e.mu.Lock()
		ls = e.listFor(s)
		if !ok || !ls.healthy(interval) {
			needProbe[s] = true
			anyProbe = true
		}
		if ok {
			if d := time.Until(ls.next); d > 0 && d < wait {
				wait = d
			}
		}
		e.mu.Unlock()
	}
	e.mu.Lock()
	e.probing = anyProbe
	e.mu.Unlock()

	if d := m.probeRound(req, needProbe); d > 0 && d < wait {
		wait = d
	} else if d > 0 && anyProbe {
		wait = d
	}
	if wait < 200*time.Millisecond {
		wait = 200 * time.Millisecond
	}
	return wait
}

// sweepList asks the list of one site and applies the answer to its channels.
func (m *Manager) sweepList(src site.OnlineListSource, siteName string, chans []*channel.Channel, req *internal.Req, interval time.Duration) {
	e := &m.presence
	want := make(map[string]struct{}, len(chans))
	byName := make(map[string]*channel.Channel, len(chans))
	for _, ch := range chans {
		n := strings.ToLower(ch.Config.Username)
		want[n] = struct{}{}
		byName[n] = ch
	}

	ctx, cancel := context.WithTimeout(internal.Urgent(context.Background()), listTimeout) // a few requests that tell the state of every channel: not worth waiting in line
	found, err := src.ListOnline(ctx, req, want)
	cancel()
	e.mu.Lock()
	ls := e.listFor(siteName)
	if !(ls.unconfigured && errors.Is(err, site.ErrListNotConfigured)) { // "not configured" again and again fills the log with nothing new
		internal.Diag("LIST %s: asked about %d channels, %d are on the air in the list, error: %v", siteName, len(want), len(found), err)
	}
	switch {
	case err == nil:
		ls.lastOK, ls.lastErr, ls.backoff, ls.unconfigured = time.Now(), "", 0, false
		ls.next = time.Now().Add(interval + time.Duration(rand.Int63n(int64(interval/10)+1)))
		e.lastAnswer = time.Now()
	case errors.Is(err, site.ErrListNotConfigured):
		ls.unconfigured, ls.lastErr = true, ""
		ls.next = time.Now().Add(listUnconfiguredRecheck)
	default:
		ls.unconfigured, ls.lastErr = false, err.Error()
		if ls.backoff == 0 {
			ls.backoff = listFirstBackoff
		} else if ls.backoff *= 2; ls.backoff > listMaxBackoff {
			ls.backoff = listMaxBackoff
		}
		ls.next = time.Now().Add(ls.backoff)
	}
	e.mu.Unlock()
	if err != nil {
		return
	}

	tagsChanged, airChanged := false, false
	for name, ch := range byName {
		p, ok := found[name]
		var pp *site.Presence
		if ok {
			pp = &p
			e.mu.Lock()
			delete(e.confirm, siteName+"__"+name)
			e.mu.Unlock()
		} else if ch.OnAir() && ch.Paused() && !ch.Online() {
			// Reported on air before, absent now. A list can miss a room while
			// the pages shift under it: ask the site about this one before
			// believing it (the answer arrives through the per-channel method).
			e.mu.Lock()
			if e.confirm == nil {
				e.confirm = map[string]struct{}{}
			}
			e.confirm[siteName+"__"+name] = struct{}{}
			e.mu.Unlock()
			continue
		}
		a, t := ch.ApplyPresence(pp)
		tagsChanged = tagsChanged || t
		airChanged = airChanged || a
	}
	// The "last seen" dates change with every on-air mark: writing the whole list each time would cost more
	// than the date is worth (and wears the disk), so those changes wait (a normal exit saves them anyway;
	// a crash loses at most this much of a date shown to the minute).
	e.mu.Lock()
	saveSeen := airChanged && time.Since(e.seenSaved) > seenSaveEvery
	if tagsChanged || saveSeen {
		e.seenSaved = time.Now()
	}
	e.mu.Unlock()
	if tagsChanged || saveSeen {
		m.SaveConfigSoon()
	}
}

// seenSaveEvery is the shortest time between two writes of the channel list that happen only because the
// "last seen" dates moved. (A variable only so that tests can change it.)
var seenSaveEvery = 30 * time.Minute

// probeShareArmed and probeShareRest split the requests of the per-channel method, once the first look at
// every channel is done, between the channels set to record by themselves and all the others. (Equal
// shares: the 66 armed channels of a 351-channel list are then asked about about 4 times as often each.)
var probeShareArmed, probeShareRest = 1, 1

// idleWeight says how long a paused channel that is not set to record by itself can wait, compared with
// the busiest ones, from when it was last on the air: one that streamed in the last 3 hours is the most
// likely to be on the air again, one not seen for weeks the least. Once the line to the site is the limit
// (it lets through about 15 requests a minute, whatever the number of channels), it is the order of the
// probes, not their number, that can be improved: each channel is asked about in proportion to its weight.
func idleWeight(lastLive int64, now time.Time) int64 {
	if lastLive == 0 {
		return 8
	}
	switch age := now.Sub(time.Unix(lastLive, 0)); {
	case age < 3*time.Hour:
		return 1
	case age < 24*time.Hour:
		return 2
	case age < 7*24*time.Hour:
		return 4
	}
	return 8
}

// idleKey orders the paused channels that are not set to record by themselves: the smaller, the sooner.
// It is minus how many times its own wait (cycle times its weight) the channel has already waited.
func idleKey(now, last, cycle, lastLive int64) int64 {
	return -int64(float64(now-last) / float64(cycle*idleWeight(lastLive, time.Unix(0, now))) * 1e6)
}

type probeCand struct {
	ch         *channel.Channel
	key        int64 // when it is due: the oldest first (within its list)
	class      int   // 0: set to record by itself; 1: shown as on the air; 2: the rest
	first      bool  // never probed
	confirming bool  // the list stopped reporting it: ask before believing it
}

// probeLists holds the channels that are due, by kind, each list ordered by whoever has waited longest.
type probeLists struct {
	confirm, live, first, armed, rest []probeCand
}

func (l *probeLists) add(c probeCand) {
	switch {
	case c.confirming:
		l.confirm = append(l.confirm, c)
	case c.class == 1:
		l.live = append(l.live, c)
	case c.first:
		l.first = append(l.first, c)
	case c.class == 0:
		l.armed = append(l.armed, c)
	default:
		l.rest = append(l.rest, c)
	}
}

func (l *probeLists) empty() bool {
	return len(l.confirm)+len(l.live)+len(l.first)+len(l.armed)+len(l.rest) == 0
}

// chooseProbes fills the slots of a round. A channel the list stopped reporting is confirmed first. One
// slot goes to a channel shown as on the air that is due (they are few, and when one stops the card has
// to say so). Channels never asked about come next, the armed ones before the others, so that every card
// gets its first answer soon after a start. Once everything has been asked about once, the remaining
// slots are shared between the armed channels and the others in the proportion of probeShareArmed to
// probeShareRest (a share nobody is waiting for goes to the other), so neither can starve the other.
func chooseProbes(l *probeLists, slots int, credit *[2]int) []probeCand {
	for _, list := range []*[]probeCand{&l.confirm, &l.live, &l.first, &l.armed, &l.rest} {
		sort.SliceStable(*list, func(i, j int) bool { return (*list)[i].key < (*list)[j].key })
	}
	var out []probeCand
	take := func(list *[]probeCand) {
		out = append(out, (*list)[0])
		*list = (*list)[1:]
	}
	for len(l.confirm) > 0 && len(out) < slots {
		take(&l.confirm)
	}
	if len(l.live) > 0 && len(out) < slots {
		take(&l.live)
	}
	for len(l.first) > 0 && len(out) < slots {
		take(&l.first)
	}
	for len(out) < slots && len(l.armed)+len(l.rest) > 0 {
		switch {
		case len(l.rest) == 0:
			take(&l.armed)
		case len(l.armed) == 0:
			take(&l.rest)
		default:
			credit[0] += probeShareArmed
			credit[1] += probeShareRest
			if credit[0] >= credit[1] {
				credit[0] -= probeShareArmed + probeShareRest
				take(&l.armed)
			} else {
				credit[1] -= probeShareArmed + probeShareRest
				take(&l.rest)
			}
		}
	}
	// the rest of the live ones fill what is left when nothing else was due
	for len(l.live) > 0 && len(out) < slots {
		take(&l.live)
	}
	return out
}

// probeRound runs the per-channel method for one small batch of channels and
// returns how long to wait before the next batch (0 = nothing was due).
func (m *Manager) probeRound(req *internal.Req, needProbe map[string]bool) time.Duration {
	e := &m.presence
	var lists probeLists
	armedN, liveN, idleN := 0, 0, 0
	firstRound := false
	started := time.Now()
	now := started.UnixNano()

	e.mu.Lock()
	confirm := e.confirm
	e.mu.Unlock()

	var stale []string // ids waiting for a confirmation that can no longer happen
	m.Channels.Range(func(_, v any) bool {
		ch := v.(*channel.Channel)
		id := ch.Config.Site + "__" + strings.ToLower(ch.Config.Username)
		eligible, last := ch.ProbeCandidate()
		if !eligible {
			if _, ok := confirm[id]; ok {
				stale = append(stale, id)
			}
			return true
		}
		_, confirming := confirm[id]
		if !needProbe[ch.Config.Site] && !confirming {
			return true
		}
		// The channels that will start recording when they go on air matter most, and next those shown as
		// on the air (when they stop, the card has to say so). But the line to the site only lets through
		// about 15 requests a minute, so a cycle over hundreds of channels takes far longer than the
		// cycle itself: nothing may go first for good or the rest would never be asked about (see
		// chooseProbes for how the requests are shared).
		armed := ch.AutoActive()
		class := 2
		cycle := int64(probeCycle)
		switch {
		case armed:
			armedN++
			class = 0
		case ch.OnAir():
			liveN++
			class = 1
			cycle = int64(probeLiveCycle)
		default:
			idleN++
			cycle *= int64(probeIdleFactor)
		}
		if confirming || last == 0 || now-last >= cycle {
			key := last + cycle
			switch {
			case confirming:
				key = -1
			case last == 0 && armed:
				key = 0
			case last == 0:
				key = 1
			case class == 2: // the one that has waited longest compared with how long it can wait first
				key = idleKey(now, last, cycle, ch.LastLiveUnix())
			}
			if last == 0 {
				firstRound = true
			}
			if confirming {
				class = 0
			}
			lists.add(probeCand{ch, key, class, last == 0, confirming})
		}
		return true
	})
	if len(stale) > 0 {
		e.mu.Lock()
		for _, id := range stale {
			delete(e.confirm, id)
		}
		e.mu.Unlock()
	}
	if lists.empty() {
		return 0
	}
	due := chooseProbes(&lists, probeWorkers, &e.credit)

	var wg sync.WaitGroup
	var mu sync.Mutex
	blocked := false
	armedDue, liveDue, firstDue := 0, 0, 0
	for _, c := range due {
		switch {
		case c.first:
			firstDue++
		case c.class == 0:
			armedDue++
		case c.class == 1:
			liveDue++
		}
		wg.Add(1)
		go func(ch *channel.Channel, low bool) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if low {
				ctx = internal.Low(ctx)
			}
			cardID := entity.ChannelID(ch.Config.Site, ch.Config.Username)
			m.hub.publish(hubMessage{event: "probe-on", data: []byte(cardID)}) // the open pages light its card up
			err := ch.ProbeAvailability(ctx, req)
			cancel()
			m.hub.publish(hubMessage{event: "probe-off", data: []byte(cardID)})
			if err != nil {
				internal.Diag("PROBE %s: %v", ch.Config.Username, err)
			}
			id := ch.Config.Site + "__" + strings.ToLower(ch.Config.Username)
			e.mu.Lock()
			if err == nil {
				delete(e.confirm, id)
				e.lastAnswer = time.Now()
			}
			e.mu.Unlock()
			if errors.Is(err, internal.ErrCloudflareBlocked) {
				mu.Lock()
				blocked = true
				mu.Unlock()
			}
		}(c.ch, c.class == 2)
	}
	wg.Wait()

	n := armedN + (liveN*int(probeCycle)+int(probeLiveCycle)-1)/int(probeLiveCycle) + (idleN+probeIdleFactor-1)/probeIdleFactor // channels' worth of probes per cycle
	wait := probeSpacing(n, len(due), firstRound)
	// The pause is counted from the start of the batch: while the line to the site holds the batch back (a
	// round of three takes 11 s at a request every 3.6 s) nothing may be added to that, or the line sits idle
	// between two rounds (12 % of its capacity in the logs).
	if wait -= time.Since(started); wait < 0 {
		wait = 0
	}
	internal.Diag("PROBE round: %d channels probed (%d for the first time, %d set to record by themselves, %d shown on the air), the next in %s", len(due), firstDue, armedDue, liveDue, wait)
	e.mu.Lock()
	if blocked {
		if e.probeBlock == 0 {
			e.probeBlock = time.Minute
		} else if e.probeBlock *= 2; e.probeBlock > probeMaxBlock {
			e.probeBlock = probeMaxBlock
		}
		if e.probeBlock > wait {
			wait = e.probeBlock
		}
	} else {
		e.probeBlock = 0
	}
	e.mu.Unlock()
	return max(wait+time.Duration(rand.Int63n(int64(wait/5)+1)), time.Millisecond) // 0 would mean "nothing was due"
}

// probeSpacing is the pause after a batch of `batch` probes when n channels are
// waiting for one.
func probeSpacing(n, batch int, firstRound bool) time.Duration {
	if firstRound {
		return probeFirstSpacing
	}
	if n < 1 {
		n = 1
	}
	if batch < 1 {
		batch = 1
	}
	d := probeCycle * time.Duration(batch) / time.Duration(n)
	if d < probeMinSpacing {
		d = probeMinSpacing
	}
	if d > probeMaxSpacing {
		d = probeMaxSpacing
	}
	return d
}

// cloudflareBlockedRecently reports whether Cloudflare is blocking many channels at once (as
// many as CFGlobalThreshold, and at least a tenth of them), in which case more requests would
// only make it worse. One blocked channel must not silence the others: it retries on its own.
func (m *Manager) cloudflareBlockedRecently() bool {
	blocked := 0
	m.cfBlocksMu.Lock()
	for _, t := range m.cfBlocks {
		if time.Since(t) < presenceCFQuiet {
			blocked++
		}
	}
	m.cfBlocksMu.Unlock()
	if blocked == 0 {
		return false
	}
	total := 0
	m.Channels.Range(func(_, _ any) bool { total++; return true })
	need := 3
	if server.Config != nil && server.Config.CFGlobalThreshold > 0 {
		need = server.Config.CFGlobalThreshold
	}
	return blocked >= max(need, total/10)
}

// PresenceStatus says how the "on air" marks are being kept up to date.
func (m *Manager) PresenceStatus() server.PresenceStatus {
	e := &m.presence
	e.mu.Lock()
	defer e.mu.Unlock()
	st := server.PresenceStatus{Method: "", AgeSec: -1}
	for name, ls := range e.lists {
		if ls.healthy(presenceInterval()) {
			st.Method = "list"
		} else if st.Method == "" && e.probing {
			st.Method = "probe"
		}
		if ls.unconfigured && name == "chaturbate" {
			st.Detail = "no-list-config"
		} else if ls.lastErr != "" && st.Detail == "" {
			st.Detail = "list-failing"
		}
	}
	if st.Method == "" && e.probing {
		st.Method = "probe"
	}
	if !e.lastAnswer.IsZero() {
		st.AgeSec = int(time.Since(e.lastAnswer).Seconds())
	}
	return st
}
