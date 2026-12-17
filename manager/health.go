package manager

import (
	"fmt"
	"runtime"
	"time"

	"github.com/HeapOfChaos/goondvr/channel"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/persist"
)

// The health loop writes to the log file (only) what is needed to tell, afterwards, why the program
// or its page seemed frozen: a line every healthEvery with the load of the program and of the line to
// the site, and a line whenever the program itself did not run for a while (the computer was asleep or
// very busy, or the program was stopped), which no other line can say because nothing is written then.
// (Variables only so that tests can shorten them.)
var (
	healthTick  = 10 * time.Second
	healthEvery = 5 * time.Minute
	healthStall = 30 * time.Second // a tick this late means the program did not run
)

func (m *Manager) healthLoop() {
	last, lastLine := wall(time.Now()), time.Time{}
	for range time.Tick(healthTick) {
		now := wall(time.Now())
		if late, ok := stalled(last, now); ok {
			internal.Diag("STALL the program did not run for %s (the computer was asleep or very busy, or the program was stopped, or the clock was changed); the page may have looked frozen meanwhile", late.Round(time.Second))
		}
		last = now
		if now.Sub(lastLine) >= healthEvery {
			lastLine = now
			internal.Diag("%s", m.healthLine())
			if s := internal.Sensors(); s != "" {
				internal.Diag("%s", s)
			}
		}
	}
}

// wall drops the monotonic reading: it does not run while the computer sleeps, and a sleep is exactly
// what has to show.
func wall(t time.Time) time.Time { return t.Round(0) }

// stalled says whether more time than a tick went by between two beats, and by how much.
func stalled(last, now time.Time) (time.Duration, bool) {
	late := now.Sub(last) - healthTick
	return late, late > healthStall
}

// What the program had used and written at the last HEALTH line.
var lastUse struct {
	at           time.Time
	cpu          time.Duration
	wrote, rec   uint64
	saves, bytes uint64 // files persist wrote, and their size
}

var startedAt = time.Now()

// usageText says, for the interval since the last line, how much processor the program really used (user
// and kernel, which the counter of the scheduler leaves out) and how much it wrote to disk, split into
// what went into recordings and everything else (log, lists, indexes). "" where the system does not tell.
func usageText() string {
	cpu, wrote, ok := internal.ProcessUsage()
	if !ok {
		return ""
	}
	rec, now := internal.Recorded(), time.Now()
	from := lastUse.at
	if from.IsZero() {
		from = startedAt
	}
	span := now.Sub(from)
	text := ""
	if span > 0 {
		dRec, dWrote := rec-lastUse.rec, wrote-lastUse.wrote
		if lastUse.at.IsZero() {
			dRec, dWrote = rec, wrote
		}
		other := uint64(0)
		if dWrote > dRec {
			other = dWrote - dRec
		}
		dCPU := cpu - lastUse.cpu
		text = fmt.Sprintf(" proc-cpu=%.1f%%-of-one-core writes=%s(recordings %s, other %s)in-%s total-written=%s",
			100*float64(dCPU)/float64(span), mib(dWrote), mib(dRec), mib(other), span.Round(time.Second), mib(wrote))
	}
	saves, size := persist.Written()
	if span > 0 {
		text += fmt.Sprintf(" lists-saved=%d(%dKiB)", saves-lastUse.saves, (size-lastUse.bytes)>>10)
	}
	lastUse.at, lastUse.cpu, lastUse.wrote, lastUse.rec, lastUse.saves, lastUse.bytes = now, cpu, wrote, rec, saves, size
	return text
}

func mib(b uint64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.2fGiB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%.1fMiB", float64(b)/(1<<20))
}

func (m *Manager) healthLine() string {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	total, recording, onAir := 0, 0, 0
	m.Channels.Range(func(_, v any) bool {
		ch := v.(*channel.Channel)
		total++
		if ch.Online() {
			recording++
		} else if ch.OnAir() {
			onAir++
		}
		return true
	})
	m.presence.mu.Lock()
	answered := "never"
	if !m.presence.lastAnswer.IsZero() {
		answered = time.Since(m.presence.lastAnswer).Round(time.Second).String() + " ago"
	}
	m.presence.mu.Unlock()
	return fmt.Sprintf("HEALTH channels=%d recording=%d shown-on-air=%d browsers=%d goroutines=%d heap=%dMiB %s (%s)%s; the site last answered about channels %s; %s",
		total, recording, onAir, m.hub.count(), runtime.NumGoroutine(), ms.HeapAlloc>>20, internal.OwnLoad(), internal.CoresSummary(), usageText(), answered, internal.PaceSummary("chaturbate.com"))
}
