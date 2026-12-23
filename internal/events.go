package internal

import (
	"sync"
	"time"
)

// EventLine is one thing that happened to a channel, for the event list of the page: on the air,
// recording, paused, private, banned, hours recording... Kind is a short word; the page writes the
// sentence in its own language, with User and Arg.
type EventLine struct {
	Seq  uint64 `json:"seq"`
	At   int64  `json:"at"` // unix seconds
	Kind string `json:"kind"`
	Site string `json:"site,omitempty"`
	User string `json:"user,omitempty"`
	Arg  string `json:"arg,omitempty"`
}

// eventsKept is how many events are remembered. They are only in memory: a list that is written to the
// disk on every change would cost the SSD for nothing, and the log file already keeps the history.
const eventsKept = 800

var events struct {
	mu       sync.Mutex
	seq      uint64
	list     []EventLine
	throttle map[string]int64 // site|user|kind -> unix time of the last one that went in
}

// Note adds an event to the list.
func Note(kind, site, user, arg string) { note(kind, site, user, arg, 0) }

// NoteEvery is Note, but a channel is not given the same kind of event more than once per every: a
// private show or a block that comes and goes would fill the list with the same line.
func NoteEvery(every time.Duration, kind, site, user, arg string) {
	note(kind, site, user, arg, every)
}

func note(kind, site, user, arg string, every time.Duration) {
	now := time.Now().Unix()
	events.mu.Lock()
	defer events.mu.Unlock()
	if every > 0 {
		key := site + "|" + user + "|" + kind
		if last, ok := events.throttle[key]; ok && now-last < int64(every/time.Second) {
			return
		}
		if events.throttle == nil || len(events.throttle) > 4096 {
			events.throttle = map[string]int64{}
		}
		events.throttle[key] = now
	}
	events.seq++
	events.list = append(events.list, EventLine{Seq: events.seq, At: now, Kind: kind, Site: site, User: user, Arg: arg})
	if over := len(events.list) - eventsKept; over > 0 {
		events.list = append(events.list[:0], events.list[over:]...)
	}
}

// EventsSince returns the events after seq (0 = all that are kept), oldest first, and the number of the
// last one, which the page asks for next time.
func EventsSince(seq uint64) ([]EventLine, uint64) {
	events.mu.Lock()
	defer events.mu.Unlock()
	i := len(events.list)
	for i > 0 && events.list[i-1].Seq > seq {
		i--
	}
	return append([]EventLine(nil), events.list[i:]...), events.seq
}

// resetEvents empties the list (tests).
func resetEvents() {
	events.mu.Lock()
	events.seq, events.list, events.throttle = 0, nil, nil
	events.mu.Unlock()
}
