package manager

import (
	"sync/atomic"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
)

// noteLongRecordingsEvery is how often the recordings are looked at for the "hours recording" events; the
// shortest milestone is an hour, so a minute is plenty. (A variable only so that tests can shorten it.)
var noteLongRecordingsEvery = time.Minute

var noteLongRecordingsAt atomic.Int64 // unix nanoseconds of the last look

// noteLongRecordings is called by the presence loop; it tells each channel that has been recording for hours
// to put the milestone in the event list (at most once per noteLongRecordingsEvery).
func (m *Manager) noteLongRecordings() {
	now := time.Now().UnixNano()
	last := noteLongRecordingsAt.Load()
	if now-last < int64(noteLongRecordingsEvery) || !noteLongRecordingsAt.CompareAndSwap(last, now) {
		return
	}
	m.Channels.Range(func(_, v any) bool {
		v.(*channel.Channel).NoteLongRecording()
		return true
	})
}
