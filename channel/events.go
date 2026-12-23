package channel

import (
	"strconv"
	"time"

	"github.com/HeapOfChaos/goondvr/internal"
)

// recordingMilestones are the lengths of an unbroken recording that the event list mentions.
var recordingMilestones = []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 8 * time.Hour, 12 * time.Hour, 24 * time.Hour}

// noteAir puts in the event list that the channel went on or off the air (a channel being recorded says so with "rec" and "recend").
func (ch *Channel) noteAir(live bool) {
	kind := "off"
	if live {
		kind = "live"
	}
	internal.Note(kind, ch.Config.Site, ch.Config.Username, "")
}

// NoteLongRecording puts in the event list that the channel has been recording for hours without a break, each time it
// reaches the next of recordingMilestones. The manager calls it every little while.
func (ch *Channel) NoteLongRecording() {
	ch.stateMu.Lock()
	if !ch.IsOnline || ch.onlineSince.IsZero() {
		ch.stateMu.Unlock()
		return
	}
	age, n := time.Since(ch.onlineSince), ch.hoursSaid
	for n < len(recordingMilestones) && age >= recordingMilestones[n] {
		n++
	}
	if n == ch.hoursSaid {
		ch.stateMu.Unlock()
		return
	}
	ch.hoursSaid = n
	site, user := ch.Config.Site, ch.Config.Username
	ch.stateMu.Unlock()
	internal.Note("hours", site, user, strconv.Itoa(int(recordingMilestones[n-1]/time.Hour)))
}
