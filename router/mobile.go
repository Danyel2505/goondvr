package router

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/mobile"
	"github.com/HeapOfChaos/goondvr/server"
	"github.com/gin-gonic/gin"
)

// Mobile is the access of the Android app (see package mobile). It is set by main before the router starts.
var Mobile *mobile.Service

var userRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// MobileThumb gives the picture of a channel to the phone, through the same memory cache as the web page.
func MobileThumb(ctx context.Context, id string, live bool) ([]byte, string, bool) {
	if live {
		if u := server.Manager.GetChannelLiveThumb(ctx, id); u != "" {
			return fetchThumb(ctx, u, "https://stripchat.com/", liveThumbTTL)
		}
		if site, user, ok := strings.Cut(id, "__"); ok && site == "chaturbate" && userRe.MatchString(user) {
			return fetchThumb(ctx, channel.ThumbBase+user+".jpg", "", liveThumbTTL)
		}
	}
	if u := server.Manager.GetChannelThumb(id); u != "" {
		return fetchThumb(ctx, u, "", cardThumbTTL)
	}
	return nil, "", false
}

func fetchThumb(ctx context.Context, u, referer string, ttl time.Duration) ([]byte, string, bool) {
	if e, ok := thumbs.get(u); ok {
		return e.data, e.contentType, true
	}
	req := internal.NewMediaReq()
	if referer != "" {
		req = internal.NewMediaReqWithReferer(referer)
	}
	b, err := req.GetBytes(ctx, u)
	if err != nil || len(b) == 0 {
		return nil, "", false
	}
	ct := http.DetectContentType(b)
	thumbs.put(u, b, ct, ttl)
	return b, ct, true
}

// The Settings → Mobile panel of the web page talks to these. They change who can reach the PC, so a page of
// another site must not be able to call them with the browser's saved login: they need a header that only a
// script of this page can add (a browser asks permission first for such a header on another site).
func mobileGuard(c *gin.Context) bool {
	if Mobile == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mobile access is not available in this mode"})
		return false
	}
	if c.GetHeader("X-Requested-With") != "goondvr" {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return false
	}
	return true
}

func mobileStatus(c *gin.Context) gin.H {
	return gin.H{"mobile": Mobile.Status(), "web_protected": server.Config.AdminPassword != ""}
}

// MobileStatus tells the panel how the access is set up and which phones are paired.
func MobileStatus(c *gin.Context) {
	if mobileGuard(c) {
		c.JSON(http.StatusOK, mobileStatus(c))
	}
}

// MobileApply saves the settings of the access (on/off, port, who may connect, the name of this PC).
func MobileApply(c *gin.Context) {
	if !mobileGuard(c) {
		return
	}
	port, _ := strconv.Atoi(strings.TrimSpace(c.PostForm("port")))
	err := Mobile.Apply(mobile.Settings{Enabled: c.PostForm("enabled") == "true", Port: port, Allow: c.PostForm("allow"), Name: c.PostForm("name")})
	out := mobileStatus(c)
	if err != nil {
		out["error"] = err.Error()
	}
	c.JSON(http.StatusOK, out)
}

// MobilePair makes a one-time pairing link for a new phone.
func MobilePair(c *gin.Context) {
	if !mobileGuard(c) {
		return
	}
	p, err := Mobile.NewPairing(c.PostForm("host"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, p)
}

// MobileRevoke unpairs a phone.
func MobileRevoke(c *gin.Context) {
	if !mobileGuard(c) {
		return
	}
	if err := Mobile.Revoke(c.Param("id")); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, mobileStatus(c))
}
