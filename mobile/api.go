package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/server"
)

// Deps is what the service needs from the rest of the program.
type Deps struct {
	// Thumb returns the picture of a channel (the preview when live is true, otherwise the profile card).
	Thumb func(ctx context.Context, channelID string, live bool) (data []byte, contentType string, ok bool)
	// SaveSettings writes settings.json after the global settings changed.
	SaveSettings func() error
}

// SetDeps connects the service to the rest of the program (before Start).
func (s *Service) SetDeps(d Deps) {
	s.mu.Lock()
	s.deps = d
	s.mu.Unlock()
}

const maxBody = 64 << 10

type ctxKey struct{}

// Handler is the whole API of the app. Everything but /api/v1/pair needs the token of a paired phone.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/pair", s.handlePair)
	mux.HandleFunc("GET /api/v1/state", s.auth(s.handleState))
	mux.HandleFunc("GET /api/v1/thumb/{id}", s.auth(s.handleThumb))
	mux.HandleFunc("POST /api/v1/channels", s.auth(s.handleAdd))
	mux.HandleFunc("POST /api/v1/channel/{id}/{action}", s.auth(s.handleAction))
	mux.HandleFunc("GET /api/v1/channel/{id}/settings", s.auth(s.handleChannelSettings))
	mux.HandleFunc("POST /api/v1/channel/{id}/settings", s.auth(s.handleChannelSettingsSave))
	mux.HandleFunc("GET /api/v1/settings", s.auth(s.handleGlobalSettings))
	mux.HandleFunc("POST /api/v1/settings", s.auth(s.handleGlobalSettingsSave))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// holdBack answers 429 to an address that has failed too often; it reports whether it did.
func (s *Service) holdBack(w http.ResponseWriter, ip string) bool {
	if wait, bad := s.blocked(ip); bad {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		writeErr(w, http.StatusTooManyRequests, "too many failed attempts: wait a few minutes")
		return true
	}
	return false
}

func (s *Service) auth(next func(http.ResponseWriter, *http.Request, Device)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if s.holdBack(w, ip) {
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			s.fail(ip)
			writeErr(w, http.StatusUnauthorized, "not paired")
			return
		}
		d, ok := s.authenticate(tok, ip)
		if !ok {
			s.fail(ip)
			writeErr(w, http.StatusUnauthorized, "this phone is not paired (or was revoked)")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next(w, r, d)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "the request is not valid JSON")
		return false
	}
	return true
}

// ---- pairing

func (s *Service) handlePair(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if s.holdBack(w, ip) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var in struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	token, d, err := s.pair(in.Code, in.Name)
	if err != nil {
		log.Printf("WARN  mobile: pairing from %s refused: %v", ip, err)
		if errors.Is(err, errBadCode) {
			s.fail(ip)
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	log.Printf("INFO  mobile: phone %q paired from %s", d.Name, ip)
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "id": d.ID, "name": s.ServerName(), "version": s.version})
}

// ---- state

type diskState struct {
	Used  uint64  `json:"used"`
	Total uint64  `json:"total"`
	Pct   float64 `json:"pct"`
}

type chanState struct {
	ID      string   `json:"id"`
	User    string   `json:"user"`
	Site    string   `json:"site"`
	Rank    int      `json:"rank"` // 0 recording, 1 on air not recording, 2 off air trying, 3 off air paused
	Live    bool     `json:"live"` // on air (recorded or not)
	Rec     bool     `json:"rec"`
	Paused  bool     `json:"paused"`
	Auto    bool     `json:"auto"`
	Wait    bool     `json:"wait,omitempty"` // auto-record is waiting for free disk space
	Viewers int      `json:"viewers,omitempty"`
	Seen    int64    `json:"seen,omitempty"` // unix seconds it was last on air
	Title   string   `json:"title,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Dur     string   `json:"dur,omitempty"`
	Size    string   `json:"size,omitempty"`
	Det     string   `json:"det,omitempty"` // "" off, "none", "error" or the label of the match
}

type stateResp struct {
	V        int         `json:"v"`
	Name     string      `json:"name"`
	Version  string      `json:"version"`
	Disk     diskState   `json:"disk"`
	Rec      int         `json:"recording"`
	Up       int64       `json:"uptime"`
	Presence string      `json:"presence"`
	Channels []chanState `json:"channels"`
}

func chanOf(c *entity.ChannelInfo) chanState {
	cs := chanState{ID: c.ChannelID, User: c.Username, Site: c.Site, Rank: c.Rank, Live: c.Live(), Rec: c.IsOnline,
		Paused: c.IsPaused, Auto: c.Settings.AutoRecord, Wait: c.AutoWaiting, Viewers: c.NumViewers, Seen: c.LastSeenUnix,
		Title: c.RoomTitle, Tags: c.Tags}
	if c.IsOnline {
		cs.Dur, cs.Size = c.Duration, c.Filesize
	}
	switch d := c.Detect; {
	case !d.On:
	case d.Error != "":
		cs.Det = "error"
	case d.Matching && d.Label != "":
		cs.Det = d.Label
	case d.Matching:
		cs.Det = "match"
	default:
		cs.Det = "none"
	}
	return cs
}

func (s *Service) handleState(w http.ResponseWriter, r *http.Request, _ Device) {
	infos := server.Manager.ChannelInfo()
	st := server.Manager.GetStats()
	out := stateResp{V: 1, Name: s.ServerName(), Version: s.version, Rec: st.RecordingCount, Up: st.UptimeSeconds,
		Presence: st.Presence.Method, Disk: diskState{Used: st.DiskUsedBytes, Total: st.DiskTotalBytes, Pct: st.DiskPercent},
		Channels: make([]chanState, 0, len(infos))}
	for _, c := range infos {
		out.Channels = append(out.Channels, chanOf(c))
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- pictures

func (s *Service) handleThumb(w http.ResponseWriter, r *http.Request, _ Device) {
	s.mu.Lock()
	thumb := s.deps.Thumb
	s.mu.Unlock()
	if thumb == nil {
		writeErr(w, http.StatusNotFound, "no pictures")
		return
	}
	live := r.URL.Query().Get("live") != "0"
	data, ct, ok := thumb(r.Context(), r.PathValue("id"), live)
	if !ok {
		writeErr(w, http.StatusNotFound, "no picture")
		return
	}
	if !strings.HasPrefix(ct, "image/") {
		ct = "application/octet-stream"
	}
	etag := `"` + fingerprint(data)[:16] + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=5")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// ---- actions

func find(id string) *entity.ChannelInfo {
	for _, c := range server.Manager.ChannelInfo() {
		if c.ChannelID == id {
			return c
		}
	}
	return nil
}

func (s *Service) handleAction(w http.ResponseWriter, r *http.Request, _ Device) {
	id, action := r.PathValue("id"), r.PathValue("action")
	if action != "pause" && action != "resume" && action != "remove" {
		writeErr(w, http.StatusNotFound, "unknown action")
		return
	}
	if find(id) == nil {
		writeErr(w, http.StatusNotFound, "that channel does not exist")
		return
	}
	var err error
	switch action {
	case "pause":
		err = server.Manager.PauseChannel(id)
	case "resume":
		err = server.Manager.ResumeChannel(id)
	case "remove":
		err = server.Manager.StopChannel(id)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const maxAdd = 20

// handleAdd adds channels with the defaults of Settings (resolution, frame rate, file name, limits).
func (s *Service) handleAdd(w http.ResponseWriter, r *http.Request, _ Device) {
	var in struct {
		Username string `json:"username"`
		Site     string `json:"site"`
	}
	if !decode(w, r, &in) {
		return
	}
	names := strings.Split(in.Username, ",")
	if len(names) > maxAdd {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("add %d channels at most at once", maxAdd))
		return
	}
	cfg := server.Config
	var errs []string
	added := 0
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		err := server.Manager.CreateChannel(&entity.ChannelConfig{
			Username: n, Site: entity.NormalizeSite(in.Site), Framerate: cfg.Framerate, Resolution: cfg.Resolution,
			Pattern: cfg.Pattern, MaxDuration: cfg.MaxDuration, MaxFilesize: cfg.MaxFilesize, CreatedAt: time.Now().Unix(),
		}, true)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		added++
	}
	code := http.StatusOK
	if added == 0 {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, map[string]any{"added": added, "errors": errs})
}
