package internal

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HeapOfChaos/goondvr/server"
)

// Req represents an HTTP client with customized settings.
type Req struct {
	client  *http.Client
	isMedia bool   // when true, omits browser-spoofing headers not needed for CDN media requests
	referer string // CDN Referer/Origin override; only used when isMedia is true
}

// pageTransport carries the page requests of every channel and of the presence
// engine. Each channel used to have a transport of its own, so each kept its own
// connection (and its two goroutines and TLS buffers) open to the same site, and
// opened a new one after a pause; sharing it, HTTP/2 serves all of them over one.
// Media requests keep a transport per recording: segments are big and a lost
// packet on a shared connection would stall all the recordings at once.
var pageTransport = sync.OnceValue(func() *http.Transport {
	t := CreateTransport()
	t.MaxIdleConnsPerHost = 32 // if a site only speaks HTTP/1.1, many channels can still keep a connection warm (the default keeps 2)
	return t
})

// NewReq creates a new HTTP client for Chaturbate page requests.
func NewReq() *Req {
	return &Req{
		client: &http.Client{
			Transport: pageTransport(),
		},
	}
}

// NewMediaReq creates a new HTTP client for CDN media requests (playlists, segments).
// It omits headers like X-Requested-With that are only needed for Chaturbate page fetches.
func NewMediaReq() *Req {
	return &Req{
		client: &http.Client{
			Transport: newMediaTransport(),
		},
		isMedia: true,
	}
}

// NewMediaReqWithReferer creates a media HTTP client that sends the given URL as
// Referer and Origin instead of the Chaturbate defaults. Use this for non-Chaturbate CDNs.
func NewMediaReqWithReferer(referer string) *Req {
	return &Req{
		client: &http.Client{
			Transport: newMediaTransport(),
		},
		isMedia: true,
		referer: referer,
	}
}

// CreateTransport initializes a custom HTTP transport.
func CreateTransport() *http.Transport {
	// The DefaultTransport allows user changes the proxy settings via environment variables
	// such as HTTP_PROXY, HTTPS_PROXY.
	defaultTransport := http.DefaultTransport.(*http.Transport)

	newTransport := defaultTransport.Clone()
	newTransport.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
	}
	return newTransport
}

// Get sends an HTTP GET request and returns the response as a string.
func (h *Req) Get(ctx context.Context, url string) (string, error) {
	resp, err := h.GetBytes(ctx, url)
	if err != nil {
		return "", fmt.Errorf("get bytes: %w", err)
	}
	return string(resp), nil
}

// GetBytes sends an HTTP GET request and returns the response as a byte slice.
func (h *Req) GetBytes(ctx context.Context, url string) ([]byte, error) {
	return h.get(ctx, url, false)
}

// GetSegmentBytes is GetBytes for a media segment, read into a buffer of the pool of the
// optimized recording method; the caller gives it back with PutSegBuf when it is done.
func (h *Req) GetSegmentBytes(ctx context.Context, url string) ([]byte, error) {
	return h.get(ctx, url, true)
}

func (h *Req) get(ctx context.Context, url string, pooled bool) ([]byte, error) {
	started := time.Now()
	req, cancel, err := h.CreateRequest(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	defer cancel()
	waited := time.Since(started) // the wait for the turn (see pacer.go), before the request itself
	ext := path.Ext(req.URL.Path)
	playlist := ext == ".m3u8"
	logged := !pooled && (ext == "" || playlist) // pages, APIs and playlists, not segments: only these go to the log file
	var remote atomic.Value                      // the address of the server that answered: its family says IPv4 or IPv6
	if logged && fileLog != nil {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(i httptrace.GotConnInfo) { remote.Store(i.Conn.RemoteAddr().String()) },
		}))
	}
	how := func() string { // how the request was made, for the log file
		s, _ := remote.Load().(string)
		return " via=" + s
	}

	resp, err := h.client.Do(req)
	if err != nil {
		withoutQuery(err)
		if logged {
			Diag("HTTP GET %s%s -> error after %s (waited %s): %s%s", req.URL.Host, req.URL.Path, time.Since(started)-waited, waited, err, how())
		}
		h.linkFailed(ctx)
		return nil, fmt.Errorf("client do: %w", err)
	}
	defer resp.Body.Close()
	if h.isMedia && !playlist {
		if p := Link(); p.Stall > 0 {
			resp.Body = newStallBody(resp.Body, p.Stall, cancel)
		}
	}

	if server.Config.Debug && resp.StatusCode >= 400 {
		fmt.Printf("[DEBUG] HTTP %d: %s\n", resp.StatusCode, req.URL)
	}

	if resp.StatusCode == http.StatusNotFound {
		if logged {
			Diag("HTTP GET %s%s -> 404 took=%s waited=%s%s", req.URL.Host, req.URL.Path, time.Since(started)-waited, waited, how())
		}
		return nil, ErrNotFound
	}

	var b []byte
	if pooled {
		b, err = readBodyPooled(resp.Body, resp.ContentLength)
	} else {
		b, err = readBody(resp)
	}
	fail := func(e error) ([]byte, error) {
		if pooled {
			PutSegBuf(b)
		}
		return nil, e
	}
	if err != nil {
		h.linkFailed(ctx)
		return fail(fmt.Errorf("read body: %w", err))
	}
	if h.isMedia && playlist && resp.StatusCode < 400 {
		LinkLatency(time.Since(started) - waited) // a playlist is small: its time is the latency of the link
	}

	if server.Config.Debug && shouldDumpDebugResponse(resp, b) {
		dumpDebugResponse(req.URL.String(), resp, b)
	}

	blocked := isCloudflareBlockedResponse(resp, b)
	if logged && !(playlist && resp.StatusCode < 400 && !blocked) { // a recording asks for its playlist every second or two: only the failures
		line := fmt.Sprintf("HTTP GET %s%s -> %d took=%s waited=%s bytes=%d%s", req.URL.Host, req.URL.Path, resp.StatusCode, time.Since(started)-waited, waited, len(b), how())
		if resp.StatusCode >= 400 || blocked {
			line += " blocked=" + fmt.Sprint(blocked) + " " + answerSummary(resp, b)
		}
		Diag("%s", line)
	}
	// Check for Cloudflare protection
	if blocked {
		h.paceBlocked(strings.ToLower(req.URL.Host))
		return fail(ErrCloudflareBlocked)
	}
	// Check for Age Verification
	if mayBePage(resp, b) && bytes.Contains(b, []byte("Verify your age")) {
		return fail(ErrAgeVerification)
	}

	if resp.StatusCode == http.StatusForbidden {
		// The site said "forbidden": it still matches ErrPrivateStream, but carries what it answered
		// because it is not necessarily a private show (the site also says it to what it rejects).
		return fail(WithDetail(forbidden{body: head(b)}, fmt.Sprintf("HTTP 403 from %s%s; %s", req.URL.Host, req.URL.Path, answerSummary(resp, b))))
	}

	if h.isMedia && resp.StatusCode >= 400 {
		// An error page of the CDN is not video: it used to be written into the recording as if it were.
		if resp.StatusCode == http.StatusGone {
			return fail(ErrNotFound)
		}
		return fail(fmt.Errorf("HTTP %d from %s%s", resp.StatusCode, req.URL.Host, req.URL.Path))
	}

	return b, err
}

// linkFailed notes that a request to a video server failed because of the network (not because
// the caller gave up) and drops the connections that are not in use: after a cut the one that was
// being used may be dead without anybody knowing, and the next request would wait on it too.
func (h *Req) linkFailed(ctx context.Context) {
	if !h.isMedia || ctx.Err() != nil {
		return
	}
	LinkFailure()
	h.client.CloseIdleConnections()
}

// withoutQuery takes the query off the address that a failed request carries in its error (the
// address of a video playlist holds a token), because the error ends up in the console and in the
// log file. The error is changed in place.
func withoutQuery(err error) {
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.RawQuery, u.Fragment = "", ""
			ue.URL = u.String()
		}
	}
}

// RedirectLocation asks for url without following redirects and returns where the answer points
// (an absolute address), or "" when it is not a redirect.
func (h *Req) RedirectLocation(ctx context.Context, url string) (string, error) {
	req, cancel, err := h.CreateRequest(ctx, url)
	if err != nil {
		return "", fmt.Errorf("new request: %w", err)
	}
	defer cancel()

	c := *h.client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		withoutQuery(err)
		return "", fmt.Errorf("client do: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode > 399 {
		return "", nil
	}
	loc, err := resp.Location()
	if err != nil {
		return "", nil // a redirect without a usable address says nothing
	}
	return loc.String(), nil
}

// CreateRequest constructs an HTTP GET request with necessary headers.
func (h *Req) CreateRequest(ctx context.Context, url string) (*http.Request, context.CancelFunc, error) {
	if err := h.paceWait(ctx, hostOf(url)); err != nil { // the wait for the turn is not part of the 10 s
		return nil, func() {}, err
	}
	ctx = context.WithValue(ctx, pacedKey{}, true)
	timeout := 10 * time.Second // timed out after 10 seconds
	if h.isMedia {              // the video servers: as much patience as the link needs (10 s on an ordinary one)
		p, u := Link(), url
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		if timeout = p.SegTimeout; path.Ext(u) == ".m3u8" {
			timeout = p.Timeout
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, cancel, err
	}
	h.SetRequestHeaders(req)
	if server.Config.Debug {
		dumpDebugRequest(req)
	}
	return req, cancel, nil
}

// DoRequest executes an already-constructed *http.Request and returns the
// response body as a string. This allows callers to set extra headers on the
// request before executing it (e.g. site-specific Referer or X-Requested-With).
func (h *Req) DoRequest(req *http.Request) (string, error) {
	if req.Context().Value(pacedKey{}) == nil { // not made by CreateRequest
		if err := h.paceWait(req.Context(), strings.ToLower(req.URL.Host)); err != nil {
			return "", err
		}
	}
	if server.Config.Debug {
		dumpDebugRequest(req)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		withoutQuery(err)
		return "", fmt.Errorf("client do: %w", err)
	}
	defer resp.Body.Close()

	b, err := readBody(resp)
	if err != nil {
		return "", fmt.Errorf("read body: %w", err)
	}

	if server.Config.Debug && shouldDumpDebugResponse(resp, b) {
		dumpDebugResponse(req.URL.String(), resp, b)
	}

	// Check for Cloudflare protection
	if isCloudflareBlockedResponse(resp, b) {
		h.paceBlocked(strings.ToLower(req.URL.Host))
		return "", ErrCloudflareBlocked
	}
	// Check for Age Verification
	if mayBePage(resp, b) && bytes.Contains(b, []byte("Verify your age")) {
		return "", ErrAgeVerification
	}

	if resp.StatusCode == http.StatusForbidden {
		return "", forbidden{body: head(b)}
	}

	return string(b), nil
}

// SetRequestHeaders applies necessary headers to the request.
func (h *Req) SetRequestHeaders(req *http.Request) {
	if h.isMedia {
		ref := h.referer
		if ref == "" {
			ref = "https://chaturbate.com/"
		}
		req.Header.Set("Referer", ref)
		req.Header.Set("Origin", strings.TrimRight(ref, "/"))
	} else {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("Pragma", "no-cache")
		req.Header.Set("Priority", "u=0")
		req.Header.Set("Sec-Fetch-Dest", "empty")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Referer", deriveBrowserReferer(req.URL))

		// X-Requested-With helps bypass Cloudflare on chaturbate.com page fetches.
		// Do NOT send it to CDN media hosts (mmcdn.com) as it may cause rejection.
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	if server.Config.UserAgent != "" {
		req.Header.Set("User-Agent", server.Config.UserAgent)
	}
	if shouldSendConfiguredCookies(req.URL) {
		if cookieHeader := NormalizeCookieString(server.Config.Cookies); cookieHeader != "" {
			req.Header.Set("Cookie", cookieHeader)
		}
	}
}

func shouldSendConfiguredCookies(target *url.URL) bool {
	if target == nil {
		return false
	}

	host := strings.ToLower(target.Hostname())
	if host == "" {
		return false
	}

	if configuredHost := configuredCookieHost(); configuredHost != "" {
		return host == configuredHost || strings.HasSuffix(host, "."+configuredHost)
	}

	return host == "chaturbate.com" || strings.HasSuffix(host, ".chaturbate.com")
}

func configuredCookieHost() string {
	domain := strings.TrimSpace(server.Config.Domain)
	if domain == "" {
		return ""
	}
	u, err := url.Parse(domain)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func DumpParseFailure(label, body string) {
	if !server.Config.Debug {
		return
	}
	body = strings.TrimSpace(body)
	end := len(body)
	if end > 1200 {
		end = 1200
	}
	fmt.Printf("[DEBUG] %s parse failure: body_len=%d\n", label, len(body))
	if end > 0 {
		fmt.Printf("[DEBUG] %s body preview:\n%s\n", label, body[:end])
	}
	if body == "" {
		fmt.Printf("[DEBUG] %s body preview: <empty>\n", label)
	}
}

func NormalizeCookieString(cookieStr string) string {
	cookieStr = strings.TrimSpace(cookieStr)
	if cookieStr == "" {
		return ""
	}

	lines := strings.FieldsFunc(cookieStr, func(r rune) bool {
		return r == '\n' || r == '\r'
	})
	parts := make([]string, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i == 0 && strings.HasPrefix(strings.ToLower(line), "cookie:") {
			line = strings.TrimSpace(line[len("cookie:"):])
		}
		if line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "; ")
}

func SanitizeCookieString(cookieStr string) string {
	return serializeCookieEntries(filterImportedCookieEntries(parseCookieEntries(cookieStr)))
}

type cookieEntry struct {
	name  string
	value string
}

func parseCookieEntries(cookieStr string) []cookieEntry {
	cookieStr = NormalizeCookieString(cookieStr)
	if cookieStr == "" {
		return nil
	}

	pairs := strings.Split(cookieStr, ";")
	entries := make([]cookieEntry, 0, len(pairs))
	for _, pair := range pairs {
		parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		if name == "" {
			continue
		}
		entries = append(entries, cookieEntry{name: name, value: value})
	}
	return entries
}

func filterImportedCookieEntries(entries []cookieEntry) []cookieEntry {
	if len(entries) == 0 {
		return nil
	}

	filtered := make([]cookieEntry, 0, len(entries))
	for _, entry := range entries {
		if shouldIgnoreImportedCookie(entry.name) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func shouldIgnoreImportedCookie(name string) bool {
	name = strings.TrimSpace(strings.ToLower(name))
	return strings.HasPrefix(name, "tbu_")
}

func serializeCookieEntries(entries []cookieEntry) string {
	if len(entries) == 0 {
		return ""
	}

	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		parts = append(parts, fmt.Sprintf("%s=%s", entry.name, entry.value))
	}
	return strings.Join(parts, "; ")
}

// MergeCookieUpdate preserves the existing cookie jar when the user only pastes
// a replacement cf_clearance value from the browser. Any fuller cookie input
// replaces the stored cookie string as-is.
func MergeCookieUpdate(existing, incoming string) string {
	incoming = SanitizeCookieString(incoming)
	if incoming == "" {
		return ""
	}

	incomingEntries := parseCookieEntries(incoming)
	if len(incomingEntries) != 1 || incomingEntries[0].name != "cf_clearance" {
		return incoming
	}

	existingEntries := parseCookieEntries(SanitizeCookieString(existing))
	if len(existingEntries) == 0 {
		return incoming
	}

	updated := false
	for i := range existingEntries {
		if existingEntries[i].name == "cf_clearance" {
			existingEntries[i].value = incomingEntries[0].value
			updated = true
			break
		}
	}
	if !updated {
		existingEntries = append(existingEntries, incomingEntries[0])
	}

	return serializeCookieEntries(filterImportedCookieEntries(existingEntries))
}

// ExtractBrowserImport parses a browser-exported request blob, such as Firefox
// "Copy as cURL", and extracts the Cookie and User-Agent headers when present.
func ExtractBrowserImport(raw string) (cookieHeader, userAgent string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}

	headerLines := extractHeaderLines(raw)
	for _, headerLine := range headerLines {
		name, value, ok := strings.Cut(headerLine, ":")
		if !ok {
			continue
		}

		switch strings.ToLower(strings.TrimSpace(name)) {
		case "cookie":
			cookieHeader = serializeCookieEntries(filterImportedCookieEntries(parseCookieEntries(value)))
		case "user-agent":
			userAgent = strings.TrimSpace(value)
		}
	}

	return cookieHeader, userAgent
}

func extractHeaderLines(raw string) []string {
	normalized := strings.ReplaceAll(raw, "\\\r\n", " ")
	normalized = strings.ReplaceAll(normalized, "\\\n", " ")

	var headers []string
	segments := strings.Split(normalized, "-H ")
	if len(segments) > 1 {
		for _, segment := range segments[1:] {
			segment = strings.TrimSpace(segment)
			if segment == "" {
				continue
			}

			headerLine, ok := parseQuotedSegment(segment)
			if ok {
				headers = append(headers, headerLine)
			}
		}
		if len(headers) > 0 {
			return headers
		}
	}

	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(line), "cookie:") || strings.HasPrefix(strings.ToLower(line), "user-agent:") {
			headers = append(headers, line)
		}
	}
	return headers
}

func parseQuotedSegment(segment string) (string, bool) {
	if segment == "" {
		return "", false
	}

	quote := segment[0]
	if quote != '\'' && quote != '"' {
		return "", false
	}

	end := strings.IndexByte(segment[1:], quote)
	if end < 0 {
		return "", false
	}

	return segment[1 : 1+end], true
}

func cookieDebugInfo(cookieStr string) []string {
	cookieStr = NormalizeCookieString(cookieStr)
	if cookieStr == "" {
		return nil
	}

	pairs := strings.Split(cookieStr, ";")
	info := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		if name == "" {
			continue
		}
		info = append(info, fmt.Sprintf("%s(len=%d)", name, len(value)))
	}
	sort.Strings(info)
	return info
}

func shouldDumpDebugResponse(resp *http.Response, body []byte) bool {
	return resp.StatusCode >= 400 || looksLikeHTMLResponse(resp, body) || isCloudflareBlockPage(resp, body)
}

func looksLikeHTMLResponse(resp *http.Response, body []byte) bool {
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/html") {
		return true
	}

	bodyStart := strings.ToLower(strings.TrimSpace(string(body[:min(len(body), 512)])))
	return strings.HasPrefix(bodyStart, "<!doctype html") ||
		strings.HasPrefix(bodyStart, "<html") ||
		strings.Contains(bodyStart, "<head") ||
		strings.Contains(bodyStart, "<body")
}

func isCloudflareBlockPage(resp *http.Response, body []byte) bool {
	content := strings.ToLower(string(body))
	return strings.Contains(content, "<title>just a moment...</title>") ||
		strings.Contains(content, "cf-browser-verification") ||
		strings.Contains(content, "cf_chl_") ||
		strings.Contains(content, "challenge-platform") ||
		(strings.Contains(content, "cloudflare") && looksLikeHTMLResponse(resp, body))
}

// maxPageBytes is the largest answer that can be a challenge or age-verification
// page (they are a few hundred KB of HTML at most).
const maxPageBytes = 1 << 20

// mayBePage reports whether a body is worth searching for the text of a challenge
// or age-verification page. A video segment is not: searching it meant copying it
// to a string, lower-casing it and reading it seven times, ten times its size in
// garbage for every segment of every channel being recorded.
func mayBePage(resp *http.Response, body []byte) bool {
	if len(body) > maxPageBytes {
		return false
	}
	ct := resp.Header.Get("Content-Type")
	return !(len(ct) >= 6 && (strings.EqualFold(ct[:6], "video/") || strings.EqualFold(ct[:6], "audio/")))
}

// readBody reads a whole answer. With a known length the buffer is made once at
// its final size (io.ReadAll grows it from 512 bytes, copying it again and again).
func readBody(resp *http.Response) ([]byte, error) {
	if n := resp.ContentLength; n > 0 && n <= 64<<20 { // a server that lies about its size cannot make us reserve more
		buf := bytes.NewBuffer(make([]byte, 0, n+bytes.MinRead))
		_, err := buf.ReadFrom(resp.Body)
		return buf.Bytes(), err
	}
	return io.ReadAll(resp.Body)
}

func isCloudflareBlockedResponse(resp *http.Response, body []byte) bool {
	if resp == nil {
		return false
	}
	if mayBePage(resp, body) && isCloudflareBlockPage(resp, body) {
		return true
	}
	if resp.StatusCode == http.StatusTeapot {
		serverHeader := strings.ToLower(resp.Header.Get("Server"))
		if strings.Contains(serverHeader, "cloudflare") {
			return true
		}
		for _, cookie := range resp.Header.Values("Set-Cookie") {
			lower := strings.ToLower(cookie)
			if strings.Contains(lower, "__cf_bm=") || strings.Contains(lower, "_cfuvid=") {
				return true
			}
		}
	}
	return false
}

func dumpDebugResponse(url string, resp *http.Response, body []byte) {
	fmt.Printf("[DEBUG] HTTP response for %s (status %d)\n", url, resp.StatusCode)
	tmpFile, err := os.CreateTemp("", "chaturbate-debug-response-*.http")
	if err != nil {
		fmt.Printf("[DEBUG]   Failed to create temp file: %v\n", err)
		return
	}
	defer tmpFile.Close()

	if _, err := fmt.Fprintf(tmpFile, "URL: %s\nStatus: %s\n", url, resp.Status); err != nil {
		fmt.Printf("[DEBUG]   Failed to write temp file: %v\n", err)
		return
	}
	if err := resp.Header.Write(tmpFile); err != nil {
		fmt.Printf("[DEBUG]   Failed to write headers: %v\n", err)
		return
	}
	if _, err := tmpFile.WriteString("\n"); err != nil {
		fmt.Printf("[DEBUG]   Failed to write separator: %v\n", err)
		return
	}
	if _, err := tmpFile.Write(body); err != nil {
		fmt.Printf("[DEBUG]   Failed to write body: %v\n", err)
		return
	}

	fmt.Printf("[DEBUG]   Full response written to: %s\n", tmpFile.Name())
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func deriveBrowserReferer(target *url.URL) string {
	base := strings.TrimRight(server.Config.Domain, "/")
	if base == "" {
		base = "https://chaturbate.com"
	}
	if target == nil {
		return base + "/"
	}

	trimmedPath := strings.Trim(target.Path, "/")
	parts := strings.Split(trimmedPath, "/")
	if len(parts) >= 3 && parts[0] == "api" {
		username := parts[2]
		if username != "" {
			return fmt.Sprintf("%s/%s/", base, username)
		}
	}

	return base + "/"
}

func dumpDebugRequest(req *http.Request) {
	fmt.Printf("[DEBUG] HTTP request %s %s\n", req.Method, req.URL.String())

	headerNames := make([]string, 0, len(req.Header))
	for name := range req.Header {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)

	for _, name := range headerNames {
		if strings.EqualFold(name, "Cookie") {
			continue
		}
		fmt.Printf("[DEBUG]   %s: %s\n", name, strings.Join(req.Header.Values(name), ", "))
	}

	cookieInfo := cookieDebugInfo(req.Header.Get("Cookie"))
	if len(cookieInfo) == 0 {
		fmt.Println("[DEBUG]   Cookies: none")
		return
	}
	fmt.Printf("[DEBUG]   Cookies: %s\n", strings.Join(cookieInfo, ", "))
}

// answerSummary is what tells who is answering and why, in a line: the headers that say whether
// it is Cloudflare's wall or the site itself, and the first words of the body. Nothing the
// answer carries for the viewer (cookies) is included.
func answerSummary(resp *http.Response, body []byte) string {
	text := strings.Join(strings.Fields(string(body[:min(len(body), 600)])), " ")
	if len(text) > 120 {
		text = text[:120] + "…"
	}
	return fmt.Sprintf("server=%q cf-mitigated=%q content-type=%q body=%q", resp.Header.Get("Server"), resp.Header.Get("Cf-Mitigated"), resp.Header.Get("Content-Type"), text)
}
