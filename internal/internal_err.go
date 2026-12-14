package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

var (
	ErrChannelExists     = errors.New("channel exists")
	ErrChannelNotFound   = errors.New("channel not found")
	ErrCloudflareBlocked = errors.New("blocked by Cloudflare; try with `-cookies` and `-user-agent`")
	ErrAgeVerification   = errors.New("age verification required; try with `-cookies` and `-user-agent`")
	ErrChannelOffline        = errors.New("channel offline")
	ErrPrivateStream         = errors.New("channel is in a private show")
	ErrForbidden             = errors.New("the site refused the request (HTTP 403)")
	ErrVideoRefused          = errors.New("the video server refused the playlist (HTTP 403)")
	ErrHiddenStream          = errors.New("channel is hidden")
	ErrRoomPasswordRequired  = errors.New("room requires a password")
	ErrPaused            = errors.New("channel paused")
	ErrStopped           = errors.New("channel stopped")
	ErrNotFound          = errors.New("segment not found (404)")
)

// ChannelNotFound marks a 404 of the room API as "there is no such channel" (deleted, banned or
// renamed); the error still matches ErrNotFound. A 404 of a playlist or a segment is not that.
func ChannelNotFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrChannelNotFound, err)
	}
	// A 403 whose JSON says the room is banned, deleted or closed to the viewer's region or gender is
	// as final as a 404: the site is not refusing the request, and it does not pass in a minute.
	var f forbidden
	if errors.As(err, &f) {
		var j struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal([]byte(f.body), &j) == nil && goneRoom.MatchString(j.Detail) {
			return WithDetail(fmt.Errorf("%w: %s", ErrChannelNotFound, j.Detail), j.Detail)
		}
	}
	return err
}

var goneRoom = regexp.MustCompile(`(?i)banned|deleted|not available to your`)

// head is the start of what the site answered, enough to read its reason.
func head(b []byte) string {
	if len(b) > 512 {
		b = b[:512]
	}
	return string(b)
}

// forbidden is an HTTP 403. It has always been taken for a private show (and still matches
// ErrPrivateStream, which is also what a 403 of a playlist or a segment means), but a room API
// that answers 403 about a channel that is on the air is refusing the request, not hiding a show:
// ErrForbidden tells the two apart.
type forbidden struct{ body string } // body: the start of what the site answered

func (forbidden) Error() string        { return "forbidden (HTTP 403)" }
func (forbidden) Is(target error) bool { return target == ErrForbidden || target == ErrPrivateStream }
