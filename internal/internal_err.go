package internal

import (
	"errors"
	"fmt"
)

var (
	ErrChannelExists     = errors.New("channel exists")
	ErrChannelNotFound   = errors.New("channel not found")
	ErrCloudflareBlocked = errors.New("blocked by Cloudflare; try with `-cookies` and `-user-agent`")
	ErrAgeVerification   = errors.New("age verification required; try with `-cookies` and `-user-agent`")
	ErrChannelOffline        = errors.New("channel offline")
	ErrPrivateStream         = errors.New("channel is in a private show")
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
	return err
}
