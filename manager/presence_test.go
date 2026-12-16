package manager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/HeapOfChaos/goondvr/site"
)

// fakeSite is a Chaturbate that answers the list and the per-channel API.
type fakeSite struct {
	mu        sync.Mutex
	listBody  string // what the list says ("" = HTTP 500)
	rooms     map[string]string
	listCalls atomic.Int32
	roomCalls atomic.Int32
	delay     time.Duration // how long a room answer takes
}

func (f *fakeSite) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/public/affiliates/onlinerooms"):
		f.listCalls.Add(1)
		if f.listBody == "" {
			http.Error(w, "boom", 500)
			return
		}
		fmt.Fprint(w, f.listBody)
	case strings.HasPrefix(r.URL.Path, "/api/chatvideocontext/"):
		f.roomCalls.Add(1)
		time.Sleep(f.delay)
		name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/chatvideocontext/"), "/")
		if b, ok := f.rooms[name]; ok {
			fmt.Fprint(w, b)
			return
		}
		fmt.Fprint(w, `{"room_status":"offline","hls_source":""}`)
	default:
		http.NotFound(w, r)
	}
}

const (
	liveRoom = `{"room_status":"public","hls_source":"http://x/m.m3u8","num_viewers":5}`
	offRoom  = `{"room_status":"offline","hls_source":""}`
)

// presenceRig builds a manager with paused channels and a fake site.
func presenceRig(t *testing.T, campaign string, names ...string) (*Manager, *fakeSite, *internal.Req) {
	t.Helper()
	f := &fakeSite{rooms: map[string]string{}}
	ts := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(ts.Close)

	oldCfg, oldMgr := server.Config, server.Manager
	server.Config = &entity.Config{Domain: ts.URL + "/", PresenceCampaign: campaign, Username: "cli"} // Username set: SaveConfig is a no-op
	m := &Manager{hub: newHub(), cfBlocks: map[string]time.Time{}}
	server.Manager = m
	for _, n := range names {
		ch := channel.New(&entity.ChannelConfig{Username: n, Site: "chaturbate", IsPaused: true})
		m.Channels.Store(entity.ChannelID("chaturbate", n), ch)
	}
	t.Cleanup(func() {
		waitFor(t, "the background saves to end", func() bool { return !m.savesRunning() }) // they read server.Config
		m.Channels.Range(func(_, v any) bool {
			ch := v.(*channel.Channel)
			ch.Stop()
			ch.WaitPublisherExit()
			ch.WaitBackground()
			return true
		})
		server.Config, server.Manager = oldCfg, oldMgr
	})
	return m, f, internal.NewReq()
}

func onAir(m *Manager, name string) bool {
	v, _ := m.Channels.Load(entity.ChannelID("chaturbate", name))
	return v.(*channel.Channel).IsAvailable()
}

func TestPresenceListMarksEveryChannelAtOnceWithoutABrowser(t *testing.T) {
	m, f, req := presenceRig(t, "camp", "alice", "bob", "carol")
	f.listBody = `{"count":2,"results":[
	  {"username":"Alice","current_show":"public","num_users":9,"tags":["a","b"]},
	  {"username":"bob","current_show":"private","num_users":2}]}`

	if m.HasViewers() {
		t.Fatal("test premise: no browser is connected")
	}
	m.presenceStep(req) // ONE step

	if !onAir(m, "alice") || onAir(m, "bob") || onAir(m, "carol") {
		t.Fatalf("alice on air, bob (private) and carol (absent) not: %v %v %v", onAir(m, "alice"), onAir(m, "bob"), onAir(m, "carol"))
	}
	if f.roomCalls.Load() != 0 {
		t.Fatalf("with a healthy list no per-channel request is needed, got %d", f.roomCalls.Load())
	}
	v, _ := m.Channels.Load(entity.ChannelID("chaturbate", "alice"))
	if got := v.(*channel.Channel).ExportInfo(); got.NumViewers != 9 || strings.Join(got.Tags, ",") != "a,b" {
		t.Fatalf("viewers/tags from the list: %+v", got)
	}
	if st := m.PresenceStatus(); st.Method != "list" || st.AgeSec < 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestPresenceFallsBackToPerChannelWhenTheListFails(t *testing.T) {
	m, f, req := presenceRig(t, "camp", "alice", "bob")
	f.listBody = "" // HTTP 500
	f.rooms["alice"] = liveRoom

	m.presenceStep(req)
	if f.listCalls.Load() != 1 {
		t.Fatalf("the list is tried first, got %d calls", f.listCalls.Load())
	}
	deadline := time.Now().Add(3 * time.Second)
	for f.roomCalls.Load() < 2 && time.Now().Before(deadline) {
		m.presenceStep(req)
	}
	if !onAir(m, "alice") || onAir(m, "bob") {
		t.Fatal("the fallback must find alice on the air")
	}
	if f.listCalls.Load() != 1 {
		t.Fatalf("a failing list must back off, but it was asked %d times", f.listCalls.Load())
	}
	if st := m.PresenceStatus(); st.Method != "probe" || st.Detail != "list-failing" {
		t.Fatalf("status = %+v", st)
	}

	// The list recovers once its back-off is over.
	f.mu.Lock()
	f.listBody = `{"count":1,"results":[{"username":"bob","current_show":"public","num_users":1}]}`
	f.mu.Unlock()
	m.ResetPresence()
	m.presenceStep(req)
	if st := m.PresenceStatus(); st.Method != "list" {
		t.Fatalf("after recovering: %+v", st)
	}
	if !onAir(m, "bob") {
		t.Fatal("bob is on the list")
	}
}

func TestPresenceWithoutAffiliateIdUsesPerChannelMethod(t *testing.T) {
	m, f, req := presenceRig(t, "", "alice")
	f.rooms["alice"] = liveRoom
	deadline := time.Now().Add(3 * time.Second)
	for !onAir(m, "alice") && time.Now().Before(deadline) {
		m.presenceStep(req)
	}
	if !onAir(m, "alice") {
		t.Fatal("per-channel method did not find alice")
	}
	if f.listCalls.Load() != 0 {
		t.Fatal("an unconfigured list must not be requested")
	}
	if st := m.PresenceStatus(); st.Method != "probe" || st.Detail != "no-list-config" {
		t.Fatalf("status = %+v", st)
	}
}

func TestPresenceDoubleChecksAChannelTheListLost(t *testing.T) {
	m, f, req := presenceRig(t, "camp", "alice")
	f.listBody = `{"count":1,"results":[{"username":"alice","current_show":"public","num_users":3}]}`
	m.presenceStep(req)
	if !onAir(m, "alice") {
		t.Fatal("alice should be on air")
	}

	// The list now misses alice, but the site still says she is live
	// (pages shifting under the sweep): she must stay on air.
	f.mu.Lock()
	f.listBody = `{"count":1,"results":[{"username":"someone","current_show":"public","num_users":3}]}`
	f.rooms["alice"] = liveRoom
	f.mu.Unlock()
	m.ResetPresence()
	m.presenceStep(req)
	if !onAir(m, "alice") {
		t.Fatal("a channel the list lost must not be marked off the air before asking the site")
	}
	for i := 0; i < 20 && f.roomCalls.Load() == 0; i++ {
		m.presenceStep(req)
	}
	if f.roomCalls.Load() == 0 || !onAir(m, "alice") {
		t.Fatalf("expected a confirmation request and alice still on air (calls=%d)", f.roomCalls.Load())
	}

	// Now the site agrees that she left.
	f.mu.Lock()
	f.rooms["alice"] = offRoom
	f.mu.Unlock()
	m.ResetPresence()
	m.presenceStep(req)
	deadline := time.Now().Add(3 * time.Second)
	for onAir(m, "alice") && time.Now().Before(deadline) {
		m.presenceStep(req)
	}
	if onAir(m, "alice") {
		t.Fatal("alice left: she must be off the air once the site confirms it")
	}
}

func TestPresenceStaysSilentWhileCloudflareBlocksManyChannels(t *testing.T) {
	m, f, req := presenceRig(t, "camp", "alice")
	f.listBody = `{"count":1,"results":[{"username":"alice","current_show":"public"}]}`
	for _, n := range []string{"one", "two", "three"} { // as many as the default threshold
		m.cfBlocks[n] = time.Now()
	}
	if d := m.presenceStep(req); d != presenceIdlePoll {
		t.Fatalf("wait = %v", d)
	}
	if f.listCalls.Load() != 0 || f.roomCalls.Load() != 0 {
		t.Fatal("no request while Cloudflare is blocking many channels")
	}
}

// One channel that is blocked must not stop the others from being looked at.
func TestOneBlockedChannelDoesNotSilenceThePresence(t *testing.T) {
	m, f, req := presenceRig(t, "camp", "alice")
	f.listBody = `{"count":1,"results":[{"username":"alice","current_show":"public"}]}`
	m.cfBlocks["someone"] = time.Now()
	m.cfBlocks["someone else"] = time.Now()
	m.presenceStep(req)
	if f.listCalls.Load() == 0 || !onAir(m, "alice") {
		t.Fatal("two blocked channels must not silence the list")
	}
	m.cfBlocks["third"] = time.Now().Add(-presenceCFQuiet - time.Second) // old news
	if m.cloudflareBlockedRecently() {
		t.Fatal("a block older than the quiet time does not count")
	}
}

func TestProbeSpacingStaysLightAndAdapts(t *testing.T) {
	if d := probeSpacing(3, 3, true); d != probeFirstSpacing {
		t.Fatalf("first round: want %v, got %v", probeFirstSpacing, d)
	}
	if d := probeSpacing(1000, probeWorkers, false); d != probeMinSpacing {
		t.Fatalf("1000 paused channels: never faster than %v, got %v", probeMinSpacing, d)
	}
	if d := probeSpacing(2, 2, false); d != probeMaxSpacing {
		t.Fatalf("2 paused channels: never slower than %v, got %v", probeMaxSpacing, d)
	}
	d := probeSpacing(90, probeWorkers, false)
	if round := d * 30; round < probeCycle*2/3 || round > probeCycle*3/2 {
		t.Fatalf("90 channels, 3 at a time: a full round takes %v, want about %v", round, probeCycle)
	}
}

func TestChannelInfoMarksTheStartOfEverySection(t *testing.T) {
	m, _, _ := presenceRig(t, "", "bob", "alice", "carol", "dave")
	set := func(name string, paused, onAir bool) {
		v, _ := m.Channels.Load(entity.ChannelID("chaturbate", name))
		ch := v.(*channel.Channel)
		ch.SetPaused(paused)
		ch.ApplyPresence(&site.Presence{Live: onAir})
	}
	set("alice", true, true)  // on air
	set("bob", true, false)   // paused
	set("carol", false, true) // on air (not paused)
	set("dave", false, false) // retrying

	var order, starts []string
	for _, c := range m.ChannelInfo() {
		order = append(order, c.Username)
		if c.SectionStart {
			starts = append(starts, c.Username)
		}
	}
	if strings.Join(order, ",") != "alice,carol,dave,bob" {
		t.Fatalf("order %v", order)
	}
	if strings.Join(starts, ",") != "alice,dave,bob" {
		t.Fatalf("section starts %v", starts)
	}
}

func TestStartUpChecksTheMostRecentlyActiveChannelsFirst(t *testing.T) {
	mk := func(user string, seen, streamed int64) *channel.Channel {
		return channel.New(&entity.ChannelConfig{Username: user, LastSeen: seen, StreamedAt: streamed})
	}
	got := byRecentActivity([]*channel.Channel{
		mk("never1", 0, 0), mk("old", 100, 0), mk("recent", 900, 0), mk("legacy", 0, 500), mk("never2", 0, 0),
	})
	var names []string
	for _, c := range got {
		names = append(names, c.Config.Username)
	}
	if want := "recent legacy old never1 never2"; strings.Join(names, " ") != want {
		t.Fatalf("order %v, want %s", names, want)
	}
}

// The channels set to record by themselves are probed first, and every cycle; the ones that are only
// shown wait for a longer cycle and give way when there are more channels than a round can ask about.
func TestArmedChannelsAreProbedFirstAndMoreOften(t *testing.T) {
	m, f, req := presenceRig(t, "", "armed", "idle1", "idle2", "idle3")
	v, _ := m.Channels.Load(entity.ChannelID("chaturbate", "armed"))
	on := true
	v.(*channel.Channel).Apply(entity.ChannelPatch{AutoRecord: &on})

	oldCycle, oldWorkers, oldFactor := probeCycle, probeWorkers, probeIdleFactor
	probeCycle, probeWorkers, probeIdleFactor = 500*time.Millisecond, 2, 3 // (the pacer spaces the probes by 250 ms: a round is not instant)
	defer func() { probeCycle, probeWorkers, probeIdleFactor = oldCycle, oldWorkers, oldFactor }()
	need := map[string]bool{"chaturbate": true}
	probed := func() (armed bool, idle int) {
		m.Channels.Range(func(_, c any) bool {
			ch := c.(*channel.Channel)
			if _, last := ch.ProbeCandidate(); last != 0 {
				if ch.Config.Username == "armed" {
					armed = true
				} else {
					idle++
				}
			}
			return true
		})
		return
	}

	// Four never probed, room for two: the armed one is surely among them.
	m.probeRound(req, need)
	if armed, idle := probed(); !armed || idle != 1 {
		t.Fatalf("first round: armed probed %v, idle probed %d (want true, 1)", armed, idle)
	}
	m.probeRound(req, need) // the other two idle ones
	if _, idle := probed(); idle != 3 {
		t.Fatalf("second round: %d idle probed, want 3", idle)
	}
	before := f.roomCalls.Load()

	// After a cycle only the armed one is due again; the idle ones wait for 3 cycles.
	time.Sleep(300 * time.Millisecond)
	m.probeRound(req, need)
	if got := f.roomCalls.Load() - before; got != 1 {
		t.Fatalf("after one cycle %d channels were probed, want only the armed one", got)
	}
	before = f.roomCalls.Load()
	time.Sleep(1200 * time.Millisecond)
	m.probeRound(req, need)
	m.probeRound(req, need)
	if got := f.roomCalls.Load() - before; got < 3 {
		t.Fatalf("after 3 cycles the idle ones are due again: only %d probes", got)
	}
}

// A paused channel that is shown as on the air is asked about before the channels that were never
// asked (or are long overdue): when it stops, the card has to say so, and it does not wait for its turn
// in a round over hundreds of channels.
func TestChannelsShownOnTheAirAreProbedBeforeTheRest(t *testing.T) {
	m, f, req := presenceRig(t, "", "live1", "idle1", "idle2", "idle3")
	f.rooms["live1"] = liveRoom
	v, _ := m.Channels.Load(entity.ChannelID("chaturbate", "live1"))
	live := v.(*channel.Channel)
	live.ApplyPresence(&site.Presence{Live: true}) // shown as on the air

	oldCycle, oldLive, oldWorkers := probeCycle, probeLiveCycle, probeWorkers
	probeCycle, probeLiveCycle, probeWorkers = time.Hour, 100*time.Millisecond, 1
	defer func() { probeCycle, probeLiveCycle, probeWorkers = oldCycle, oldLive, oldWorkers }()
	need := map[string]bool{"chaturbate": true}

	_, before := live.ProbeCandidate()
	time.Sleep(150 * time.Millisecond) // the mark is older than its cycle
	m.probeRound(req, need)            // room for one: it is the live one, not any of the three never asked
	if _, after := live.ProbeCandidate(); after <= before {
		t.Fatal("the channel shown on the air was not asked about first")
	}
	if got := f.roomCalls.Load(); got != 1 {
		t.Fatalf("%d channels were asked about, want 1", got)
	}

	// and when the site says it stopped, the mark goes
	f.mu.Lock()
	f.rooms["live1"] = offRoom
	f.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	m.probeRound(req, need)
	if live.IsAvailable() {
		t.Fatal("the mark of a channel that stopped is still there")
	}
}

// The regression of the log with 66 channels set to record by themselves: the line lets through so few
// requests that the armed channels (always due again by the time the round ends) took every slot, and
// the other 285 channels were never asked about, so the counter stuck at 66. Both groups must be served.
func TestNothingStarvesWhenTheArmedAreMoreThanARoundCanAskAbout(t *testing.T) {
	const armedN, restN, rounds = 66, 285, 400
	lastArmed, lastRest := make([]int64, armedN), make([]int64, restN)
	servedArmed, servedRest := make([]int, armedN), make([]int, restN)
	var credit [2]int
	for r := int64(1); r <= rounds; r++ {
		var l probeLists
		for i := range lastArmed { // due again at once: their cycle is shorter than a round
			l.add(probeCand{key: lastArmed[i]*1000 + int64(i), class: 0})
		}
		for i := range lastRest {
			l.add(probeCand{key: lastRest[i]*1000 + int64(i), class: 2})
		}
		for _, c := range chooseProbes(&l, 3, &credit) {
			id := int(c.key % 1000)
			if c.class == 0 {
				lastArmed[id], servedArmed[id] = r, servedArmed[id]+1
			} else {
				lastRest[id], servedRest[id] = r, servedRest[id]+1
			}
		}
	}
	for i, n := range servedRest {
		if n == 0 {
			t.Fatalf("channel %d of the others was never asked about in %d rounds", i, rounds)
		}
	}
	total := func(s []int) (n int) {
		for _, v := range s {
			n += v
		}
		return
	}
	a, o := total(servedArmed), total(servedRest)
	if a < o*9/10 || a > o*11/10 {
		t.Fatalf("armed %d, others %d: the shares are 1 to 1", a, o)
	}
}

// What goes first in a round: a confirmation, one channel shown on the air, then those never asked
// about (the armed ones first), and only then the shared slots.
func TestARoundFillsItsSlotsInOrder(t *testing.T) {
	var l probeLists
	l.add(probeCand{key: 5, class: 2})
	l.add(probeCand{key: 1, class: 2, first: true})
	l.add(probeCand{key: 0, class: 0, first: true})
	l.add(probeCand{key: 7, class: 1})
	l.add(probeCand{key: 6, class: 1})
	l.add(probeCand{key: -1, class: 0, confirming: true})
	l.add(probeCand{key: 9, class: 0})
	var credit [2]int
	got := chooseProbes(&l, 4, &credit)
	want := []int64{-1, 6, 0, 1} // confirm, the oldest live one, the armed never asked, the other never asked
	if len(got) != len(want) {
		t.Fatalf("%d chosen", len(got))
	}
	for i, c := range got {
		if c.key != want[i] {
			t.Fatalf("slot %d: key %d, want %d (all: %+v)", i, c.key, want[i], got)
		}
	}
	// with nothing else due, the live ones left and the shared ones fill a bigger round
	l = probeLists{}
	l.add(probeCand{key: 7, class: 1})
	l.add(probeCand{key: 6, class: 1})
	if got := chooseProbes(&l, 3, &credit); len(got) != 2 {
		t.Fatalf("with only two live ones due, %d were chosen", len(got))
	}
}

func TestIdleWeightGrowsWithTheTimeSinceTheChannelWasOnTheAir(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		ago  time.Duration
		want int64
	}{{time.Hour, 1}, {10 * time.Hour, 2}, {3 * 24 * time.Hour, 4}, {40 * 24 * time.Hour, 8}} {
		if got := idleWeight(now.Add(-c.ago).Unix(), now); got != c.want {
			t.Fatalf("seen %v ago: weight %d, want %d", c.ago, got, c.want)
		}
	}
	if got := idleWeight(0, now); got != 8 {
		t.Fatalf("never seen: weight %d, want 8", got)
	}
}

// With more channels than the line to the site can ask about, each is asked about in proportion to how
// recently it was on the air, and none is left out.
func TestThePausedOnesAreAskedAboutInProportionToHowRecentlyTheyStreamed(t *testing.T) {
	const hotN, coldN, ticks = 20, 100, 4000
	now := time.Now()
	type ch struct {
		last     int64
		lastLive int64
		served   int
		hot      bool
	}
	var all []*ch
	for i := 0; i < hotN; i++ {
		all = append(all, &ch{hot: true})
	}
	for i := 0; i < coldN; i++ {
		all = append(all, &ch{})
	}
	cycle := int64(4 * time.Minute)
	clock := now.UnixNano()
	for i := 0; i < ticks; i++ { // one probe a tick, a tick being 4 s
		clock += int64(4 * time.Second)
		var best *ch
		var bestKey int64
		for _, c := range all {
			if c.last == 0 {
				c.last = clock - cycle // as if asked once, a cycle ago
			}
			if c.hot {
				c.lastLive = clock/1e9 - 3600 // always seen an hour ago, however long the test runs
			}
			if k := idleKey(clock, c.last, cycle, c.lastLive); best == nil || k < bestKey {
				best, bestKey = c, k
			}
		}
		best.last, best.served = clock, best.served+1
	}
	hot, cold := 0, 0
	for i, c := range all {
		if c.served == 0 {
			t.Fatalf("channel %d was never asked about", i)
		}
		if i < hotN {
			hot += c.served
		} else {
			cold += c.served
		}
	}
	ratio := float64(hot) / hotN / (float64(cold) / coldN) // asked about per channel, hot over cold
	if ratio < 6 || ratio > 10 {
		t.Fatalf("a channel seen in the last hours is asked about %.1f times as often as one not seen for weeks, want about 8", ratio)
	}
}

// The pause between rounds is counted from the start of the batch: when the batch itself took longer
// than the pause (the line to the site holds it back), the next round does not wait any more.
func TestTheRoundsDoNotAddAPauseWhenTheLineAlreadyHoldsThemBack(t *testing.T) {
	m, f, req := presenceRig(t, "", "a", "b")
	f.mu.Lock()
	f.delay = 80 * time.Millisecond // each answer takes longer than the pause below
	f.mu.Unlock()
	oldMin, oldMax, oldFirst := probeMinSpacing, probeMaxSpacing, probeFirstSpacing
	probeMinSpacing, probeMaxSpacing, probeFirstSpacing = 20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	defer func() { probeMinSpacing, probeMaxSpacing, probeFirstSpacing = oldMin, oldMax, oldFirst }()
	d := m.probeRound(req, map[string]bool{"chaturbate": true})
	if d <= 0 || d > 5*time.Millisecond {
		t.Fatalf("the pause after a round that took longer than the spacing is %v, want almost none (but not 0, which means \"nothing was due\")", d)
	}
}

// The open pages light a card up while its channel is being asked about.
func TestTheCardsOfTheChannelsBeingAskedAboutAreAnnounced(t *testing.T) {
	m, _, req := presenceRig(t, "", "a")
	sub, _ := m.hub.subscribe(nil, 0)
	defer m.hub.unsubscribe(sub)
	m.probeRound(req, map[string]bool{"chaturbate": true})
	id := entity.ChannelID("chaturbate", "a")
	var got string
	for len(sub.ch) > 0 {
		got += string(<-sub.ch)
	}
	on, off := strings.Index(got, "event: probe-on\ndata: "+id+"\n"), strings.Index(got, "event: probe-off\ndata: "+id+"\n")
	if on < 0 || off < on {
		t.Fatalf("probe-on must come first and then probe-off for %s, got:\n%s", id, got)
	}
}
