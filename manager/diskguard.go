package manager

import (
	"log"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
)

// The free-space limit of auto-record only keeps new recordings from starting. The ones that are
// already running used to go on until the disk was full: every write failed, the files were left
// damaged and not even the channel list could be saved (seen in a log: five recordings, the disk
// full at 19:04). diskGuard pauses the recordings of a disk that is down to a fifth of that limit
// (never less than a GiB), which ends the files properly; a channel that records automatically
// starts again by itself once the limit is reached again, any other waits for the person to resume it.
// A channel whose auto-record has the free-space condition turned off is left alone.
//
// (Variable only so that tests can shorten it.)
var diskGuardEvery = 20 * time.Second

var diskGuardAt atomic.Int64 // unix nanoseconds of the last look

// criticalFree is the free space under which recordings are stopped.
func criticalFree() uint64 {
	var limit uint64
	if server.Config != nil && server.Config.AutoMinFreeGB > 0 {
		limit = uint64(server.Config.AutoMinFreeGB) * gib
	}
	return max(gib, limit/5)
}

// diskGuard is called by the presence loop; it looks at the disks at most every diskGuardEvery.
func (m *Manager) diskGuard() {
	now := time.Now().UnixNano()
	last := diskGuardAt.Load()
	if now-last < int64(diskGuardEvery) || !diskGuardAt.CompareAndSwap(last, now) {
		return
	}
	var recording []*channel.Channel
	m.Channels.Range(func(_, v any) bool {
		if ch := v.(*channel.Channel); ch.Online() {
			recording = append(recording, ch)
		}
		return true
	})
	if len(recording) == 0 {
		return
	}
	critical := criticalFree()
	type diskAnswer struct {
		free uint64
		ok   bool
	}
	disks := map[string]diskAnswer{} // one question per disk
	stopped := 0
	for _, ch := range recording {
		snap := ch.ConfigSnapshot()
		if snap.AutoRecord && snap.AutoNoDiskCheck {
			continue // the person turned the free-space condition off for this channel
		}
		pattern := snap.Pattern
		dir := recordingDir(pattern)
		a, seen := disks[dir]
		if !seen {
			a.free, a.ok = freeSpaceFor(pattern)
			disks[dir] = a
		}
		if !a.ok || a.free >= critical { // a disk that cannot be asked must not lose a recording
			continue
		}
		ch.Error("the disk is almost full (%.1f GB free, recording stops under %.1f GB): recording stopped so that the file is not left damaged; resume it after freeing space (auto-record starts again by itself above %d GB)",
			float64(a.free)/gib, float64(critical)/gib, server.Config.AutoMinFreeGB)
		ch.Pause()
		stopped++
	}
	if stopped > 0 {
		log.Printf("WARN  the disk is almost full: %d recording(s) stopped", stopped)
		internal.Note("disk", "", "", strconv.Itoa(stopped))
		m.SaveConfigSoon()
	}
}
