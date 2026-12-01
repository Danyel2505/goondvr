package mobile

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/server"
)

// fakeMgr is the part of the manager the API uses.
type fakeMgr struct {
	server.IManager
	mu      sync.Mutex
	chans   []*entity.ChannelInfo
	calls   []string
	patch   entity.ChannelPatch
	created []entity.ChannelConfig
	failNew bool
}

func (f *fakeMgr) ChannelInfo() []*entity.ChannelInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*entity.ChannelInfo(nil), f.chans...)
}
func (f *fakeMgr) GetStats() server.StatsResponse {
	return server.StatsResponse{DiskUsedBytes: 50, DiskTotalBytes: 100, DiskPercent: 50, UptimeSeconds: 7, RecordingCount: 1,
		Presence: server.PresenceStatus{Method: "list"}}
}
func (f *fakeMgr) note(s string) error {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
	return nil
}
func (f *fakeMgr) PauseChannel(id string) error  { return f.note("pause " + id) }
func (f *fakeMgr) ResumeChannel(id string) error { return f.note("resume " + id) }
func (f *fakeMgr) StopChannel(id string) error   { return f.note("remove " + id) }
func (f *fakeMgr) ResetPresence()                { _ = f.note("reset") }
func (f *fakeMgr) UpdateChannel(id string, p entity.ChannelPatch) error {
	if p.Detect != nil && p.Detect.Enabled && p.Detect.Model == "" {
		return fmt.Errorf("detection: choose a model")
	}
	f.mu.Lock()
	f.patch = p
	f.mu.Unlock()
	return f.note("update " + id)
}
func (f *fakeMgr) CreateChannel(c *entity.ChannelConfig, save bool) error {
	if f.failNew {
		return fmt.Errorf("already exists")
	}
	f.mu.Lock()
	f.created = append(f.created, *c)
	f.mu.Unlock()
	return nil
}

type rig struct {
	t   *testing.T
	s   *Service
	mgr *fakeMgr
	url string
	hc  *http.Client
}

// newRig starts the real service on a free port. The client pins the certificate like the phone does.
func newRig(t *testing.T) *rig {
	t.Helper()
	oldM, oldC := server.Manager, server.Config
	mgr := &fakeMgr{chans: []*entity.ChannelInfo{
		{ChannelID: "chaturbate__ana", Username: "ana", Site: "chaturbate", IsAvailable: true, IsOnline: true, Rank: 0, NumViewers: 5,
			Duration: "00:10:00", Filesize: "1 GB", LastSeenUnix: 1700000000, RoomTitle: "hi", Tags: []string{"a"},
			Settings: entity.ChannelSettings{Resolution: 1080, Framerate: 30, AutoRecord: true, Detect: entity.DetectConfig{Model: "m", Labels: []string{"x", "y"}, MinScore: 0.6, Interval: 10, Idle: 60, Pre: 5, Post: 10}.WithDefaults()},
			Detect:   entity.DetectInfo{On: true, Matching: true, Label: "x"}},
		{ChannelID: "chaturbate__bob", Username: "bob", Site: "chaturbate", IsPaused: true, Rank: 3, Settings: entity.ChannelSettings{Resolution: 720, Framerate: 60}},
	}}
	server.Manager = mgr
	server.Config = &entity.Config{Resolution: 1080, Framerate: 30, Pattern: "videos/{{.Username}}", AutoMinFreeGB: 10, FinalizeMode: "none", FFmpegContainer: "mp4", FFmpegPreset: "medium", FFmpegQuality: 23,
		Cookies: "SECRET-COOKIE", NtfyToken: "SECRET-NTFY", DetectToken: "SECRET-DET", AdminPassword: "SECRET-PW", DiscordWebhookURL: "https://hook/SECRET-HOOK", BrowserPath: "C:/SECRET-PATH"}
	t.Cleanup(func() { server.Manager, server.Config = oldM, oldC })

	s, err := New(t.TempDir(), "8080", "test")
	if err != nil {
		t.Fatal(err)
	}
	s.SetDeps(Deps{
		Thumb: func(_ context.Context, id string, live bool) ([]byte, string, bool) {
			if id != "chaturbate__ana" {
				return nil, "", false
			}
			return []byte("\xff\xd8jpegdata"), "image/jpeg", true
		},
		SaveSettings: func() error { return nil },
	})
	port := freePort(t)
	if err := s.Apply(Settings{Enabled: true, Port: port}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	r := &rig{t: t, s: s, mgr: mgr, url: fmt.Sprintf("https://127.0.0.1:%d", port)}
	r.hc = pinnedClient(s.Fingerprint())
	return r
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// pinnedClient trusts only a certificate with this SHA-256 print, whatever its name says (what the app does).
func pinnedClient(fp string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || fingerprint(raw[0]) != fp {
				return fmt.Errorf("certificate does not match the paired one")
			}
			return nil
		},
	}}}
}

func (r *rig) do(method, path, token string, body any) (int, []byte, http.Header) {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, r.url+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// pairNow pairs a phone through the link, as the app would, and returns its token.
func (r *rig) pairNow(name string) string {
	r.t.Helper()
	p, err := r.s.NewPairing("127.0.0.1")
	if err != nil {
		r.t.Fatal(err)
	}
	u, _ := url.Parse(p.Link)
	if u.Scheme != "goondvr" || u.Query().Get("f") != r.s.Fingerprint() || u.Query().Get("h") != "127.0.0.1" {
		r.t.Fatalf("bad link %s", p.Link)
	}
	code, body, _ := r.do("POST", "/api/v1/pair", "", map[string]string{"code": u.Query().Get("c"), "name": name})
	if code != 200 {
		r.t.Fatalf("pair: %d %s", code, body)
	}
	var out struct{ Token string }
	_ = json.Unmarshal(body, &struct{ Token *string }{&out.Token})
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	tok, _ := m["token"].(string)
	if len(tok) < 40 {
		r.t.Fatalf("short token %q", tok)
	}
	return tok
}

func TestPairingFlowAndToken(t *testing.T) {
	r := newRig(t)
	if code, _, _ := r.do("GET", "/api/v1/state", "", nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _, _ := r.do("GET", "/api/v1/state", "nope", nil); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	tok := r.pairNow("Pixel de Danyel")
	code, body, _ := r.do("GET", "/api/v1/state", tok, nil)
	if code != 200 {
		t.Fatalf("state: %d %s", code, body)
	}
	// the code is single use
	p, _ := r.s.NewPairing("x")
	c := strings.NewReplacer("-", "").Replace(p.Code)
	if code, _, _ := r.do("POST", "/api/v1/pair", "", map[string]string{"code": strings.ToLower(c), "name": "a"}); code != 200 {
		t.Fatalf("a code typed in lower case without dashes must work: %d", code)
	}
	if code, _, _ := r.do("POST", "/api/v1/pair", "", map[string]string{"code": p.Code, "name": "b"}); code != 403 {
		t.Fatalf("a used code must be refused: %d", code)
	}
	// revoking cuts the phone off at once
	st := r.s.Status()
	if len(st.Devices) != 2 {
		t.Fatalf("devices: %+v", st.Devices)
	}
	for _, d := range st.Devices {
		if d.Hash != "" {
			t.Fatal("the token hash must not leave the service")
		}
		if d.Name == "Pixel de Danyel" {
			if err := r.s.Revoke(d.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if code, _, _ := r.do("GET", "/api/v1/state", tok, nil); code != 401 {
		t.Fatalf("a revoked token must stop working: %d", code)
	}
}

func TestExpiredCodeIsRefused(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.s.now = func() time.Time { return now }
	p, _ := r.s.NewPairing("x")
	r.s.now = func() time.Time { return now.Add(pairingTTL + time.Second) }
	if code, _, _ := r.do("POST", "/api/v1/pair", "", map[string]string{"code": p.Code}); code != 403 {
		t.Fatalf("expired code: %d", code)
	}
}

func TestOnlyTheRightCertificateIsAccepted(t *testing.T) {
	r := newRig(t)
	bad := pinnedClient(strings.Repeat("0", 64))
	if _, err := bad.Get(r.url + "/api/v1/state"); err == nil {
		t.Fatal("a client that expects another certificate must not connect")
	}
	// the certificate survives a restart (same files), so paired phones keep working
	s2, err := New(r.s.dir, "8080", "test")
	if err != nil {
		t.Fatal(err)
	}
	if s2.Fingerprint() != r.s.Fingerprint() {
		t.Fatal("the certificate changed on restart")
	}
}

func TestPairedPhonesSurviveARestart(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	s2, err := New(r.s.dir, "8080", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.authenticate(tok, "1.2.3.4"); !ok {
		t.Fatal("the paired phone must still be known after a restart")
	}
	raw, _ := readFile(r.s.file())
	if strings.Contains(raw, tok) {
		t.Fatal("the token must never be written to disk, only its hash")
	}
}

func TestAddressesAllowed(t *testing.T) {
	cases := []struct {
		ip, mode string
		want     bool
	}{
		{"127.0.0.1", AllowTailscale, true}, {"::1", AllowTailscale, true},
		{"100.64.0.1", AllowTailscale, true}, {"100.127.255.254", AllowTailscale, true},
		{"100.128.0.1", AllowTailscale, false}, {"100.63.255.255", AllowTailscale, false},
		{"fd7a:115c:a1e0::5", AllowTailscale, true}, {"fd00::5", AllowTailscale, false},
		{"192.168.1.20", AllowTailscale, false}, {"192.168.1.20", AllowLocal, true},
		{"10.1.2.3", AllowLocal, true}, {"172.20.1.1", AllowLocal, true}, {"8.8.8.8", AllowLocal, false},
		{"8.8.8.8", AllowAny, true}, {"2001:db8::1", AllowTailscale, false},
	}
	for _, c := range cases {
		if got := allowFunc(c.mode)(net.ParseIP(c.ip)); got != c.want {
			t.Errorf("%s in mode %s: got %v want %v", c.ip, c.mode, got, c.want)
		}
	}
}

func TestFailedAttemptsBlockTheAddress(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	for i := 0; i < failLimit; i++ {
		r.do("GET", "/api/v1/state", "bad", nil)
	}
	code, _, h := r.do("GET", "/api/v1/state", tok, nil)
	if code != 429 || h.Get("Retry-After") == "" {
		t.Fatalf("after %d failures even a good token must wait: %d", failLimit, code)
	}
	// the block ends
	now := time.Now().Add(failBlock + time.Second)
	r.s.now = func() time.Time { return now }
	if code, _, _ := r.do("GET", "/api/v1/state", tok, nil); code != 200 {
		t.Fatalf("after the block: %d", code)
	}
}

func TestStateContent(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	code, body, _ := r.do("GET", "/api/v1/state", tok, nil)
	if code != 200 {
		t.Fatal(code)
	}
	var st stateResp
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.V != 1 || st.Disk.Pct != 50 || st.Rec != 1 || len(st.Channels) != 2 || st.Presence != "list" {
		t.Fatalf("state: %+v", st)
	}
	a := st.Channels[0]
	if a.ID != "chaturbate__ana" || !a.Live || !a.Rec || !a.Auto || a.Seen != 1700000000 || a.Det != "x" || a.Dur != "00:10:00" || a.Viewers != 5 {
		t.Fatalf("ana: %+v", a)
	}
	if b := st.Channels[1]; !b.Paused || b.Live || b.Rank != 3 || b.Dur != "" {
		t.Fatalf("bob: %+v", b)
	}
	for _, secret := range []string{"SECRET"} {
		if strings.Contains(string(body), secret) {
			t.Fatal("state leaks a secret")
		}
	}
}

func TestThumbAndETag(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	code, body, h := r.do("GET", "/api/v1/thumb/chaturbate__ana", tok, nil)
	if code != 200 || h.Get("Content-Type") != "image/jpeg" || !bytes.HasPrefix(body, []byte("\xff\xd8")) {
		t.Fatalf("thumb: %d %s", code, h.Get("Content-Type"))
	}
	req, _ := http.NewRequest("GET", r.url+"/api/v1/thumb/chaturbate__ana", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("If-None-Match", h.Get("ETag"))
	resp, err := r.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 304 {
		t.Fatalf("same picture must be a 304, got %d", resp.StatusCode)
	}
	if code, _, _ := r.do("GET", "/api/v1/thumb/nobody", tok, nil); code != 404 {
		t.Fatalf("unknown channel: %d", code)
	}
}

func TestActions(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	for _, a := range []string{"pause", "resume", "remove"} {
		if code, _, _ := r.do("POST", "/api/v1/channel/chaturbate__ana/"+a, tok, nil); code != 204 {
			t.Fatalf("%s: %d", a, code)
		}
	}
	if got := strings.Join(r.mgr.calls, ","); got != "pause chaturbate__ana,resume chaturbate__ana,remove chaturbate__ana" {
		t.Fatalf("calls: %s", got)
	}
	if code, _, _ := r.do("POST", "/api/v1/channel/nobody/pause", tok, nil); code != 404 {
		t.Fatalf("unknown channel: %d", code)
	}
	if code, _, _ := r.do("POST", "/api/v1/channel/chaturbate__ana/explode", tok, nil); code != 404 {
		t.Fatalf("unknown action: %d", code)
	}
	if code, _, _ := r.do("POST", "/api/v1/channel/chaturbate__ana/pause", "", nil); code != 401 {
		t.Fatalf("actions need the token: %d", code)
	}
}

func TestAddChannels(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	code, body, _ := r.do("POST", "/api/v1/channels", tok, map[string]string{"username": "cat, dog ,", "site": "stripchat"})
	if code != 200 || !strings.Contains(string(body), `"added":2`) {
		t.Fatalf("add: %d %s", code, body)
	}
	if len(r.mgr.created) != 2 || r.mgr.created[0].Username != "cat" || r.mgr.created[1].Username != "dog" ||
		r.mgr.created[0].Site != "stripchat" || r.mgr.created[0].Resolution != 1080 || r.mgr.created[0].Pattern != "videos/{{.Username}}" {
		t.Fatalf("created: %+v", r.mgr.created)
	}
	r.mgr.failNew = true
	if code, _, _ := r.do("POST", "/api/v1/channels", tok, map[string]string{"username": "cat"}); code != 400 {
		t.Fatalf("all failed: %d", code)
	}
	if code, _, _ := r.do("POST", "/api/v1/channels", tok, map[string]string{"username": strings.Repeat("a,", 25)}); code != 400 {
		t.Fatalf("too many at once: %d", code)
	}
}

func TestChannelSettings(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	code, body, _ := r.do("GET", "/api/v1/channel/chaturbate__ana/settings", tok, nil)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var sc struct {
		Title  string
		Fields []Field
	}
	if err := json.Unmarshal(body, &sc); err != nil {
		t.Fatal(err)
	}
	vals := map[string]any{}
	for _, f := range sc.Fields {
		vals[f.Key] = f.Value
	}
	if vals["resolution"] != "1080" || vals["auto_record"] != true || vals["detect_labels"] != "x, y" || vals["detect_model"] != "m" || vals["auto_disk_check"] != true {
		t.Fatalf("values: %v", vals)
	}
	// change two things; the rest of the detection block must stay as it was
	code, body, _ = r.do("POST", "/api/v1/channel/chaturbate__ana/settings", tok, map[string]any{"resolution": "720", "detect_interval": 20, "auto_disk_check": false})
	if code != 204 {
		t.Fatalf("save: %d %s", code, body)
	}
	p := r.mgr.patch
	if *p.Resolution != 720 || p.Framerate != nil || *p.AutoNoDiskCheck != true || p.Detect == nil || p.Detect.Interval != 20 || p.Detect.Model != "m" ||
		strings.Join(p.Detect.Labels, ",") != "x,y" || p.Detect.MinScore != 0.6 {
		t.Fatalf("patch: %+v detect %+v", p, p.Detect)
	}
	// a bad value changes nothing
	r.mgr.calls = nil
	for _, bad := range []map[string]any{{"resolution": "999"}, {"detect_interval": 1}, {"detect_min_score": 101}, {"auto_record": "maybe"}, {"pattern": "../../x"}, {"cookies": "x"}} {
		if code, _, _ := r.do("POST", "/api/v1/channel/chaturbate__ana/settings", tok, bad); code != 400 {
			t.Fatalf("%v: %d", bad, code)
		}
	}
	if len(r.mgr.calls) != 0 {
		t.Fatalf("nothing may be applied after a bad value: %v", r.mgr.calls)
	}
	// the manager's own checks reach the phone as a message
	code, body, _ = r.do("POST", "/api/v1/channel/chaturbate__bob/settings", tok, map[string]any{"detect_enabled": true})
	if code != 400 || !strings.Contains(string(body), "choose a model") {
		t.Fatalf("manager message: %d %s", code, body)
	}
}

func TestGlobalSettingsAreSafe(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	code, body, _ := r.do("GET", "/api/v1/settings", tok, nil)
	if code != 200 {
		t.Fatal(code)
	}
	if strings.Contains(string(body), "SECRET") {
		t.Fatal("the settings screen leaks a secret")
	}
	var sc struct{ Fields []Field }
	_ = json.Unmarshal(body, &sc)
	for _, f := range sc.Fields {
		for _, bad := range []string{"cookie", "token", "password", "webhook", "path", "dir", "url", "encoder", "agent", "ntfy"} {
			if strings.Contains(f.Key, bad) {
				t.Errorf("field %q must not be editable from the phone", f.Key)
			}
		}
	}
	if code, _, _ := r.do("POST", "/api/v1/settings", tok, map[string]any{"cookies": "x"}); code != 400 {
		t.Fatalf("cookies must be refused: %d", code)
	}
	if code, _, _ := r.do("POST", "/api/v1/settings", tok, map[string]any{"detect_token": "x"}); code != 400 {
		t.Fatalf("detector token must be refused: %d", code)
	}
	if server.Config.Cookies != "SECRET-COOKIE" || server.Config.DetectToken != "SECRET-DET" {
		t.Fatal("a secret was changed")
	}
	if code, body, _ := r.do("POST", "/api/v1/settings", tok, map[string]any{"disk_warning_percent": 95, "disk_critical_percent": 90}); code != 400 {
		t.Fatalf("warning above critical: %d %s", code, body)
	}
	if code, _, _ := r.do("POST", "/api/v1/settings", tok, map[string]any{"presence_interval": 5}); code != 400 {
		t.Fatalf("presence interval: %d", code)
	}
	if server.Config.PresenceInterval != 0 {
		t.Fatal("a refused request changed a setting")
	}
	code, body, _ = r.do("POST", "/api/v1/settings", tok, map[string]any{"default_resolution": "720", "default_framerate": 60, "auto_min_free_gb": 25, "notify_stream_online": true, "presence_interval": 120, "finalize_mode": "remux"})
	if code != 204 {
		t.Fatalf("save: %d %s", code, body)
	}
	c := server.Config
	if c.Resolution != 720 || c.Framerate != 60 || c.AutoMinFreeGB != 25 || !c.NotifyStreamOnline || c.PresenceInterval != 120 || c.FinalizeMode != "remux" {
		t.Fatalf("config: %+v", c)
	}
}

func TestBodyTooBigAndPortRules(t *testing.T) {
	r := newRig(t)
	tok := r.pairNow("Pixel")
	big := map[string]string{"username": strings.Repeat("a", maxBody+10)}
	if code, _, _ := r.do("POST", "/api/v1/channels", tok, big); code != 400 {
		t.Fatalf("huge body: %d", code)
	}
	if err := r.s.Apply(Settings{Enabled: true, Port: 8080}); err == nil {
		t.Fatal("the web page's port must be refused")
	}
	// a port in use: the error says so and the door is saved as off
	l, _ := net.Listen("tcp", ":0")
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	if err := r.s.Apply(Settings{Enabled: true, Port: busy}); err == nil {
		t.Fatal("a busy port must be reported")
	}
	if st := r.s.Status(); st.Enabled || st.Listening || st.Error == "" {
		t.Fatalf("status after a busy port: %+v", st)
	}
}

func TestFilterListenerDropsOthersBeforeAnythingIsRead(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fl := &filterListener{Listener: ln, allow: func(net.IP) bool { return false }}
	accepted := make(chan struct{})
	go func() { _, _ = fl.Accept(); close(accepted) }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("a refused address must be cut at once, got %v", err)
	}
	select {
	case <-accepted:
		t.Fatal("Accept must not return a connection that is not allowed")
	default:
	}
	_ = ln.Close()
}
