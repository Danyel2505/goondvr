package internal

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// A Variant is another way of making the requests, for when the video server refuses the plain
// one (HTTP 403 on a playlist of a channel that the site says is on the air): the headers a browser
// sends, and one family of IP addresses for everything (a server can tie what the room API gave
// to the address that asked for it, and the two requests may leave by different families).
type Variant struct {
	Name    string
	Family  int  // 4 or 6: only that family of addresses; 0: as the system chooses
	Browser bool // a browser's User-Agent and headers (when none is set in the settings)
}

var variants = []Variant{
	{Name: "browser headers", Browser: true},
	{Name: "IPv4 only", Family: 4},
	{Name: "IPv6 only", Family: 6},
	{Name: "browser headers + IPv4", Family: 4, Browser: true},
}

// browserUA is sent by the Browser variant when the settings have no User-Agent.
const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:140.0) Gecko/20100101 Firefox/140.0"

type variantKey struct{}

var chosen atomic.Pointer[Variant] // what every request uses once a variant has worked; nil = the plain way

// WithVariant makes the requests of ctx use v (nil: the plain way) whatever was chosen.
func WithVariant(ctx context.Context, v *Variant) context.Context {
	if v == nil {
		v = &Variant{}
	}
	return context.WithValue(ctx, variantKey{}, v)
}

func variantOf(ctx context.Context) Variant {
	if v, ok := ctx.Value(variantKey{}).(*Variant); ok {
		return *v
	}
	if v := chosen.Load(); v != nil {
		return *v
	}
	return Variant{}
}

// VariantName names the way the requests of ctx are made ("" for the plain one): what the shared
// answers of the site are kept apart by.
func VariantName(ctx context.Context) string { return variantOf(ctx).Name }

// variantNetwork is the network a dial uses: "tcp" becomes "tcp4" or "tcp6" for a variant that
// asks for one family.
func variantNetwork(ctx context.Context, network string) string {
	if network != "tcp" {
		return network
	}
	switch variantOf(ctx).Family {
	case 4:
		return "tcp4"
	case 6:
		return "tcp6"
	}
	return network
}

// dialer is what http.DefaultTransport dials with, but the family can be forced by a variant.
func dialContext() func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.DialContext(ctx, variantNetwork(ctx, network), addr)
	}
}

// setVariantHeaders adds what a browser sends and Go does not, for the Browser variant.
func setVariantHeaders(req *http.Request, media bool) {
	if !variantOf(req.Context()).Browser {
		return
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", browserUA)
	}
	if media {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Sec-Fetch-Dest", "empty")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
	}
}

const variantRetry = 5 * time.Minute // after a search that found nothing, the next one waits this long

var (
	variantMu   sync.Mutex
	variantFail time.Time // when the last search found nothing
)

// FindVariant is called when a video server refuses what the site said was on the air. It makes
// try (the whole look again: the room API and the playlist) with each variant, one after the
// other, and keeps the first one that works for every request from then on. It says which one it
// kept. Only one search runs at a time, and after a search that found nothing the next one waits
// variantRetry, so a channel that is really refused does not make the program try over and over.
// A result of try that is not ErrForbidden (the channel went off the air, say) ends the search
// without a verdict.
func FindVariant(ctx context.Context, try func(context.Context) error) (string, bool) {
	if !variantMu.TryLock() {
		return "", false
	}
	defer variantMu.Unlock()
	if time.Since(variantFail) < variantRetry {
		return "", false
	}
	cur := chosen.Load()
	candidates := make([]*Variant, 0, len(variants)+1)
	if cur != nil {
		candidates = append(candidates, nil) // the plain way may be the one that works again
	}
	for i := range variants {
		if cur == nil || variants[i].Name != cur.Name {
			candidates = append(candidates, &variants[i])
		}
	}
	for _, v := range candidates {
		if ctx.Err() != nil {
			return "", false
		}
		err := try(WithVariant(ctx, v))
		name := "the plain way"
		if v != nil {
			name = v.Name
		}
		Diag("VARIANT %s: %v", name, err)
		if err == nil {
			chosen.Store(v)
			return name, true
		}
		if !errors.Is(err, ErrForbidden) {
			return "", false
		}
	}
	variantFail = time.Now()
	return "", false
}
