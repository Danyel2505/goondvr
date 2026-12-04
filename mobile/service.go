// Package mobile is the access of the Android app to this program: a second, encrypted door next to the web
// page. It is off until it is turned on in Settings → Mobile.
//
// How it is protected (every layer is on its own enough to stop a stranger):
//   - TLS with a certificate this program makes for itself; the phone keeps the certificate's SHA-256 print
//     from the pairing link and accepts nothing else, so nobody can pose as the PC.
//   - Pairing is a one-time code (16 letters/numbers, valid for 10 minutes) that the person copies to the phone
//     by hand. In exchange the phone gets a random token, which is stored here only as a hash and can be
//     revoked at any time.
//   - By default only addresses of Tailscale (100.64.0.0/10) and of this computer are even answered; the
//     others are cut before the TLS handshake. Settings can widen that to the local network, or to anyone.
//   - Failed attempts are counted per address and the address is blocked for a while after a few.
//   - The API cannot read or change cookies, tokens, passwords, webhooks, paths or programs to run (see fields.go).
package mobile

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/HeapOfChaos/goondvr/persist"
)

const (
	DefaultPort    = 8443
	AllowTailscale = "tailscale" // Tailscale and this computer only (the default)
	AllowLocal     = "local"     // plus the local network
	AllowAny       = "any"       // anyone who can reach the port

	pairingTTL    = 10 * time.Minute
	maxPairings   = 5
	maxDevices    = 20
	failLimit     = 8               // failed attempts from one address ...
	failWindow    = time.Minute     // ... within this time ...
	failBlock     = 5 * time.Minute // ... block it for this long
	deviceNameMax = 40
)

// Settings are what Settings → Mobile edits.
type Settings struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	Allow   string `json:"allow"`
	Name    string `json:"name"` // how this PC is called in the app; empty = the computer's name
}

// Device is a phone that has been paired. Only the hash of its token is kept.
type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Hash     string `json:"hash"`
	Created  int64  `json:"created"`
	LastSeen int64  `json:"last_seen,omitempty"`
	LastIP   string `json:"last_ip,omitempty"`
}

type stored struct {
	Settings
	Devices []Device `json:"devices"`
}

type failRec struct {
	n     int
	first time.Time
	until time.Time
}

// Service is the mobile door. Create it with New, then Start it.
type Service struct {
	dir     string
	webPort string // port of the web page, which the mobile port must not use
	version string

	mu      sync.Mutex
	st      stored
	cert    tls.Certificate
	fp      string // SHA-256 of the certificate, lower-case hex
	pairs   map[string]time.Time
	fails   map[string]*failRec
	srv     *http.Server
	lastErr string
	deps    Deps
	now     func() time.Time
}

// New loads (or creates) the files of dir: mobile.json, mobile-cert.pem and mobile-key.pem.
func New(dir, webPort, version string) (*Service, error) {
	s := &Service{dir: dir, webPort: webPort, version: version, pairs: map[string]time.Time{}, fails: map[string]*failRec{}, now: time.Now}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if note, err := persist.ReadJSON(s.file(), &s.st); err != nil && !persist.IsNotExist(err) {
		return nil, fmt.Errorf("mobile settings: %w", err)
	} else if note != "" {
		fmt.Println("WARN ", note)
	}
	s.normalize()
	var err error
	if s.cert, s.fp, err = loadOrCreateCert(dir); err != nil {
		return nil, fmt.Errorf("mobile certificate: %w", err)
	}
	return s, nil
}

func (s *Service) file() string { return filepath.Join(s.dir, "mobile.json") }

func (s *Service) normalize() {
	if s.st.Port < 1024 || s.st.Port > 65535 {
		s.st.Port = DefaultPort
	}
	switch s.st.Allow {
	case AllowTailscale, AllowLocal, AllowAny:
	default:
		s.st.Allow = AllowTailscale
	}
	s.st.Name = cleanName(s.st.Name)
}

func cleanName(n string) string {
	n = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(n))
	if r := []rune(n); len(r) > deviceNameMax {
		n = string(r[:deviceNameMax])
	}
	return n
}

// saveLocked writes mobile.json (the caller holds mu). It holds secrets' hashes, so it is private to the user.
func (s *Service) saveLocked() error {
	b, err := json.MarshalIndent(&s.st, "", "  ")
	if err != nil {
		return err
	}
	return persist.WriteFile(s.file(), b, 0o600)
}

// Fingerprint is the SHA-256 of the certificate as the phone must pin it.
func (s *Service) Fingerprint() string { return s.fp }

// ServerName is how this PC is called in the app.
func (s *Service) ServerName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serverNameLocked()
}

func (s *Service) serverNameLocked() string {
	if s.st.Name != "" {
		return s.st.Name
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return cleanName(h)
	}
	return "PC"
}

// Start opens the door if it is enabled.
func (s *Service) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startLocked()
}

// Stop closes the door (the settings keep saying whether it is enabled).
func (s *Service) Stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	closeServer(srv)
}

func closeServer(srv *http.Server) {
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if srv.Shutdown(ctx) != nil {
		_ = srv.Close()
	}
}

func (s *Service) startLocked() error {
	s.lastErr = ""
	if !s.st.Enabled || s.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(s.st.Port))
	if err != nil {
		s.lastErr = err.Error()
		return err
	}
	allow := s.st.Allow
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12}
	s.srv = srv
	log.Printf("INFO  mobile: listening on port %d (who can connect: %s)", s.st.Port, allow)
	go func() {
		err := srv.Serve(tls.NewListener(&filterListener{Listener: ln, allow: allowFunc(allow), mode: allow}, cfg))
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.mu.Lock()
			s.lastErr = err.Error()
			s.mu.Unlock()
		}
	}()
	return nil
}

// Apply saves new settings and reopens the door with them. When the door cannot be opened (the port is in
// use) the error says why and the settings are saved as "off".
func (s *Service) Apply(in Settings) error {
	if in.Port != 0 && (in.Port < 1024 || in.Port > 65535) {
		return fmt.Errorf("the mobile port must be between 1024 and 65535")
	}
	if in.Allow != "" && in.Allow != AllowTailscale && in.Allow != AllowLocal && in.Allow != AllowAny {
		return fmt.Errorf("unknown access mode %q", in.Allow)
	}
	if in.Port == 0 {
		in.Port = DefaultPort
	}
	if strconv.Itoa(in.Port) == s.webPort {
		return fmt.Errorf("the mobile port cannot be the same as the web page's (%s)", s.webPort)
	}
	s.mu.Lock()
	old := s.srv
	s.srv = nil
	s.mu.Unlock()
	closeServer(old)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Settings = in
	s.normalize()
	startErr := s.startLocked()
	if startErr != nil {
		s.st.Enabled = false
	}
	if err := s.saveLocked(); err != nil {
		return fmt.Errorf("save mobile settings: %w", err)
	}
	return startErr
}

// ---- who may talk to the port

func allowFunc(mode string) func(net.IP) bool {
	return func(ip net.IP) bool {
		if mode == AllowAny {
			return true
		}
		if ip.IsLoopback() {
			return true
		}
		if v4 := ip.To4(); v4 != nil {
			if v4[0] == 100 && v4[1]&0xC0 == 64 { // 100.64.0.0/10: Tailscale
				return true
			}
		} else if tailscale6.Contains(ip) {
			return true
		}
		return mode == AllowLocal && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
	}
}

var _, tailscale6, _ = net.ParseCIDR("fd7a:115c:a1e0::/48")

// filterListener drops the connections of addresses that may not talk to the port before anything is read.
type filterListener struct {
	net.Listener
	allow func(net.IP) bool
	mode  string
	seen  map[string]time.Time // address -> when it was last reported (Accept runs in one goroutine)
}

// refused says in the console that an address was turned away, at most once a minute per address, because
// "the phone cannot connect" is otherwise silent.
func (l *filterListener) refused(a net.Addr) {
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		h = a.String()
	}
	if len(l.seen) > 200 { // a scan from many addresses must not grow the table without limit
		l.seen = nil
	}
	if l.seen == nil {
		l.seen = map[string]time.Time{}
	}
	if at, ok := l.seen[h]; ok && time.Since(at) < time.Minute {
		return
	}
	l.seen[h] = time.Now()
	log.Printf("WARN  mobile: connection from %s refused: that address is not allowed by \"Who can connect\" (%s) in Settings → Mobile", h, l.mode)
}

func (l *filterListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if ip := addrIP(c.RemoteAddr()); ip != nil && l.allow(ip) {
			return c, nil
		}
		l.refused(c.RemoteAddr())
		_ = c.Close()
	}
}

func addrIP(a net.Addr) net.IP {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP
	}
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return nil
	}
	return net.ParseIP(h)
}

// ---- failed attempts

// blocked says whether the address is being held back; when it is, it also tells for how long.
func (s *Service) blocked(ip string) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.fails[ip]; f != nil && s.now().Before(f.until) {
		return f.until.Sub(s.now()), true
	}
	return 0, false
}

func (s *Service) fail(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.fails) > 1000 { // a scan from many addresses must not grow the table without limit
		for k, f := range s.fails {
			if now.After(f.until) && now.Sub(f.first) > failWindow {
				delete(s.fails, k)
			}
		}
	}
	f := s.fails[ip]
	if f == nil || now.Sub(f.first) > failWindow {
		f = &failRec{first: now}
		s.fails[ip] = f
	}
	if f.n++; f.n >= failLimit {
		f.until = now.Add(failBlock)
	}
}

// ---- pairing

// Pairing is what the settings page shows to the person: a link to copy to the phone.
type Pairing struct {
	Link    string `json:"link"`
	Code    string `json:"code"`
	Expires int64  `json:"expires"`
}

const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0/O, 1/I

func randomCode() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	out := make([]byte, 0, 19)
	for i, x := range b {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[int(x)%len(codeAlphabet)])
	}
	return string(out)
}

func normCode(c string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(c))
}

// NewPairing makes a one-time code and the link that carries it, for the phone to open. host is the address
// the phone will use to reach this PC (see Addresses).
func (s *Service) NewPairing(host string) (Pairing, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return Pairing{}, errors.New("choose the address the phone will use")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for c, exp := range s.pairs {
		if now.After(exp) {
			delete(s.pairs, c)
		}
	}
	for len(s.pairs) >= maxPairings { // the oldest code goes
		var oldest string
		for c, exp := range s.pairs {
			if oldest == "" || exp.Before(s.pairs[oldest]) {
				oldest = c
			}
		}
		delete(s.pairs, oldest)
	}
	code := randomCode()
	exp := now.Add(pairingTTL)
	s.pairs[normCode(code)] = exp
	q := url.Values{}
	q.Set("h", host)
	q.Set("p", strconv.Itoa(s.st.Port))
	q.Set("f", s.fp)
	q.Set("c", code)
	q.Set("n", s.serverNameLocked())
	return Pairing{Link: "goondvr://pair?" + q.Encode(), Code: code, Expires: exp.Unix()}, nil
}

// pair trades a valid one-time code for a token. The code is used up whether or not the rest works.
func (s *Service) pair(code, name string) (token string, d Device, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := normCode(code)
	exp, ok := s.pairs[key]
	delete(s.pairs, key)
	if !ok || s.now().After(exp) {
		return "", Device{}, errBadCode
	}
	if len(s.st.Devices) >= maxDevices {
		return "", Device{}, fmt.Errorf("there are already %d paired phones: revoke one first", maxDevices)
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", Device{}, err
	}
	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	token = base64.RawURLEncoding.EncodeToString(raw)
	name = cleanName(name)
	if name == "" {
		name = "Phone"
	}
	d = Device{ID: hex.EncodeToString(idb), Name: name, Hash: hashToken(token), Created: s.now().Unix()}
	s.st.Devices = append(s.st.Devices, d)
	if err = s.saveLocked(); err != nil {
		s.st.Devices = s.st.Devices[:len(s.st.Devices)-1]
		return "", Device{}, fmt.Errorf("save: %w", err)
	}
	return token, d, nil
}

var errBadCode = errors.New("the pairing code is wrong or has expired")

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// authenticate finds the phone that owns the token and notes when it was last seen.
func (s *Service) authenticate(token, ip string) (Device, bool) {
	h := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Devices {
		if subtle.ConstantTimeCompare([]byte(s.st.Devices[i].Hash), []byte(h)) == 1 {
			s.st.Devices[i].LastSeen = s.now().Unix()
			s.st.Devices[i].LastIP = ip
			return s.st.Devices[i], true
		}
	}
	return Device{}, false
}

// Revoke removes a paired phone: its token stops working at once.
func (s *Service) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.st.Devices {
		if d.ID == id {
			s.st.Devices = append(s.st.Devices[:i:i], s.st.Devices[i+1:]...)
			return s.saveLocked()
		}
	}
	return errors.New("that phone is not paired")
}

// Status is what Settings → Mobile shows.
type Status struct {
	Settings
	Listening   bool     `json:"listening"`
	Error       string   `json:"error,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	Addresses   []string `json:"addresses"`
	Devices     []Device `json:"devices"`
	ServerName  string   `json:"server_name"`
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	devs := make([]Device, len(s.st.Devices))
	copy(devs, s.st.Devices)
	for i := range devs {
		devs[i].Hash = "" // never leaves this package
	}
	return Status{Settings: s.st.Settings, Listening: s.srv != nil, Error: s.lastErr, Fingerprint: s.fp,
		Addresses: Addresses(), Devices: devs, ServerName: s.serverNameLocked()}
}

// Addresses lists the addresses of this computer the phone could use, the Tailscale ones first.
func Addresses() []string {
	var ts, other []string
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := ifc.Addrs()
		for _, a := range as {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			v4 := ipn.IP.To4()
			if v4[0] == 100 && v4[1]&0xC0 == 64 {
				ts = append(ts, v4.String())
			} else {
				other = append(other, v4.String())
			}
		}
	}
	sort.Strings(ts)
	sort.Strings(other)
	return append(ts, other...)
}

// ---- the certificate

func fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

func loadOrCreateCert(dir string) (tls.Certificate, string, error) {
	certPath, keyPath := filepath.Join(dir, "mobile-cert.pem"), filepath.Join(dir, "mobile-key.pem")
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		if leaf, err := x509.ParseCertificate(c.Certificate[0]); err == nil && time.Until(leaf.NotAfter) > 30*24*time.Hour {
			return c, fingerprint(c.Certificate[0]), nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "goondvr"},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"goondvr"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := persist.Replace(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := persist.Replace(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, "", err
	}
	c, err := tls.LoadX509KeyPair(certPath, keyPath)
	return c, fingerprint(der), err
}
