package internal

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

// The video servers of Chaturbate (*.mmcdn.com) answer 403 "w3: Forbidden" to a client whose TLS
// hello is not a browser's, whatever its headers or its family of addresses: the log files of 0.23
// to 0.26 show browser headers, IPv4 only and IPv6 only all refused, while a browser gets the same
// playlist. So what a media Req asks of those servers is asked as a browser does it: the hello of
// Chrome (uTLS), HTTP/2 when the server offers it, and the headers that go with it. Everything else
// (other servers, a configured proxy) keeps the ordinary transport, and so do those requests when
// the browser way cannot even connect, so that nothing gets worse than before.

type browser struct {
	name  string
	id    utls.ClientHelloID
	ua    string
	extra [][2]string // headers that this browser sends and the ordinary client does not
}

// browsers are tried in this order: when the first one is refused (403) the next ones are asked,
// once, and the one that is not refused is kept (see tryHellos).
var browsers = [...]browser{
	{"chrome", utls.HelloChrome_133, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36", [][2]string{
		{"Sec-Ch-Ua", `"Chromium";v="133", "Not(A:Brand";v="99", "Google Chrome";v="133"`},
		{"Sec-Ch-Ua-Mobile", "?0"},
		{"Sec-Ch-Ua-Platform", `"Windows"`},
	}},
	{"firefox", utls.HelloFirefox_120, "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:120.0) Gecko/20100101 Firefox/120.0", nil},
	{"safari", utls.HelloSafari_16_0, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.0 Safari/605.1.15", nil},
}

// isVideoHost says which servers are asked the browser way (a variable only so that tests can aim it).
var isVideoHost = func(host string) bool {
	host = strings.ToLower(host)
	return host == "mmcdn.com" || strings.HasSuffix(host, ".mmcdn.com")
}

var (
	helloIdx        atomic.Int32 // the browser every request starts with
	helloConfirmed  atomic.Bool  // a request made the browser way has got something other than a 403
	helloNextSearch atomic.Int64 // unix time before which no other search for a browser is made
	stdUntil        atomic.Int64 // unix time until which the ordinary transport is used (the browser way could not connect)
	seenTLS         sync.Map     // what has been written to the log file already: it is not written for every connection
)

const searchEvery = 5 * time.Minute

var errNoH2 = errors.New("the server did not offer HTTP/2")

// handshakeError is a TLS handshake that failed: the hello of the browser was not even answered.
// That is what makes the ordinary way worth using; a refused or timed out connection is not (the
// ordinary way would meet the same).
type handshakeError struct{ err error }

func (e *handshakeError) Error() string { return "tls handshake: " + e.err.Error() }
func (e *handshakeError) Unwrap() error { return e.err }

// mediaTransport sends the requests to the video servers the browser way and all the others the
// ordinary way. Each media Req has one, like it had its own transport before.
type mediaTransport struct {
	std  *http.Transport
	mu   sync.Mutex
	kits [len(browsers)]*kit
}

// A kit is what one browser needs: an HTTP/2 transport, one for HTTP/1.1, and the servers (host:port)
// that did not offer HTTP/2, which are not asked for it again.
type kit struct {
	h2     *http2.Transport
	h1     *http.Transport
	h1only sync.Map
}

func newMediaTransport() *mediaTransport { return &mediaTransport{std: CreateTransport()} }

// CloseIdleConnections makes http.Client.CloseIdleConnections reach the connections of both ways.
func (m *mediaTransport) CloseIdleConnections() {
	m.std.CloseIdleConnections()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.kits {
		if k != nil {
			k.h2.CloseIdleConnections()
			k.h1.CloseIdleConnections()
		}
	}
}

func (m *mediaTransport) kit(i int) *kit {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kits[i] == nil {
		m.kits[i] = &kit{
			h2: &http2.Transport{
				DialTLSContext: func(ctx context.Context, _, addr string, _ *tls.Config) (net.Conn, error) {
					return dialBrowser(ctx, addr, i, true)
				},
				ReadIdleTimeout: 30 * time.Second, // a connection that went silent is found out
				PingTimeout:     15 * time.Second,
			},
			h1: &http.Transport{
				DialTLSContext:  func(ctx context.Context, _, addr string) (net.Conn, error) { return dialBrowser(ctx, addr, i, false) },
				IdleConnTimeout: 90 * time.Second,
				MaxIdleConns:    10,
			},
		}
	}
	return m.kits[i]
}

func (m *mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || !isVideoHost(req.URL.Hostname()) || time.Now().Unix() < stdUntil.Load() {
		return m.std.RoundTrip(req)
	}
	if p, _ := http.ProxyFromEnvironment(req); p != nil {
		return m.std.RoundTrip(req) // through a proxy the proxy is the one that speaks TLS to the server
	}
	i := int(helloIdx.Load())
	resp, err := m.try(req, i)
	if err != nil {
		var he *handshakeError
		if !errors.As(err, &he) || req.Context().Err() != nil {
			return nil, err
		}
		if until := time.Now().Add(searchEvery).Unix(); stdUntil.Swap(until) < time.Now().Unix() {
			Diag("TLS the browser way failed (%v); the ordinary way is used for %s", err, searchEvery)
		}
		return m.std.RoundTrip(req)
	}
	if resp.StatusCode == http.StatusForbidden && !helloConfirmed.Load() {
		resp = m.tryHellos(req, i, resp)
	} else if resp.StatusCode < 400 && helloConfirmed.CompareAndSwap(false, true) {
		Diag("TLS the video server accepts the hello of %s", browsers[i].name)
	}
	return resp, nil
}

// tryHellos is for the first 403 of the video servers, while no browser has been accepted yet: it asks
// the same again with the other browsers and keeps the first that is not refused. One search at a
// time, and none again for searchEvery after a search that found nothing. It returns the answer to use.
func (m *mediaTransport) tryHellos(req *http.Request, first int, resp *http.Response) *http.Response {
	now := time.Now()
	next := helloNextSearch.Load()
	if now.Unix() < next || !helloNextSearch.CompareAndSwap(next, now.Add(searchEvery).Unix()) {
		return resp
	}
	for j := 1; j < len(browsers); j++ {
		k := (first + j) % len(browsers)
		r, err := m.try(req, k)
		if err != nil {
			Diag("TLS hello of %s: %v", browsers[k].name, err)
			continue
		}
		resp.Body.Close()
		resp = r
		Diag("TLS hello of %s: HTTP %d", browsers[k].name, r.StatusCode)
		if r.StatusCode != http.StatusForbidden {
			helloIdx.Store(int32(k))
			helloConfirmed.Store(true)
			return resp
		}
	}
	Diag("TLS none of the %d hellos was accepted: the video server refuses more than the hello", len(browsers))
	return resp
}

// try makes the request as browsers[i] would, over HTTP/2 or, when the server does not offer it, HTTP/1.1.
func (m *mediaTransport) try(req *http.Request, i int) (*http.Response, error) {
	b := browsers[i]
	r := req.Clone(req.Context()) // a RoundTripper does not change its request
	set := func(k, v string) {
		if r.Header.Get(k) == "" {
			r.Header.Set(k, v)
		}
	}
	set("User-Agent", b.ua) // the one in the settings, if there is one, was set before and stays
	set("Accept", "*/*")
	set("Accept-Language", "en-US,en;q=0.9")
	set("Sec-Fetch-Dest", "empty")
	set("Sec-Fetch-Mode", "cors")
	set("Sec-Fetch-Site", "cross-site")
	for _, h := range b.extra {
		set(h[0], h[1])
	}
	k := m.kit(i)
	addr := r.URL.Host
	if r.URL.Port() == "" {
		addr = net.JoinHostPort(r.URL.Hostname(), "443")
	}
	if _, no := k.h1only.Load(addr); !no {
		resp, err := k.h2.RoundTrip(r)
		if !errors.Is(err, errNoH2) {
			return resp, err
		}
		k.h1only.Store(addr, true)
	}
	return k.h1.RoundTrip(r)
}

// dialBrowser connects to addr with the TLS hello of browsers[i]. With wantH2 the hello offers
// HTTP/2 as the browser does, and errNoH2 says that the server chose another protocol; without
// it the hello offers HTTP/1.1 only, because that is all the transport that uses it speaks.
func dialBrowser(ctx context.Context, addr string, i int, wantH2 bool) (net.Conn, error) {
	d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	// Like the rest of the program (CreateTransport), the certificate is not checked: it is public video.
	cfg := &utls.Config{ServerName: host, InsecureSkipVerify: true}
	id := browsers[i].id
	var c *utls.UConn
	if wantH2 {
		c = utls.UClient(raw, cfg, id)
	} else {
		spec, err := utls.UTLSIdToSpec(id)
		if err != nil {
			raw.Close()
			return nil, err
		}
		for _, e := range spec.Extensions {
			if a, ok := e.(*utls.ALPNExtension); ok {
				a.AlpnProtocols = []string{"http/1.1"}
			}
		}
		c = utls.UClient(raw, cfg, utls.HelloCustom)
		if err := c.ApplyPreset(&spec); err != nil {
			raw.Close()
			return nil, err
		}
	}
	if err := c.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, &handshakeError{err}
	}
	proto := c.ConnectionState().NegotiatedProtocol
	if wantH2 && proto != "h2" {
		c.Close()
		return nil, errNoH2
	}
	if _, seen := seenTLS.LoadOrStore(browsers[i].name+" "+proto, true); !seen {
		Diag("TLS connected to %s with the hello of %s, protocol %q", host, browsers[i].name, proto)
	}
	return c, nil
}
