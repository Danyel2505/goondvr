package channel

import (
	"testing"
	"time"
)

// A channel that stays off the air asks less often, so the checks of the rest are not held back;
// one that was on the air a moment ago asks again soon, because it most likely dropped for a moment.
func TestAChannelOffForLongAsksLessOften(t *testing.T) {
	const long = 48 * time.Hour // time since it was last seen
	for _, c := range []struct {
		interval, off, seen, want time.Duration
	}{
		{time.Minute, 0, long, time.Minute}, // just resumed, never seen on the air: no burst of checks
		{time.Minute, 19*time.Minute + 59*time.Second, long, time.Minute},
		{time.Minute, 20 * time.Minute, long, 2 * time.Minute},
		{time.Minute, 2*time.Hour - time.Second, long, 2 * time.Minute},
		{time.Minute, 2 * time.Hour, long, 3 * time.Minute},
		{time.Minute, 30 * time.Hour, long, 3 * time.Minute},
		{5 * time.Minute, 3 * time.Hour, long, 15 * time.Minute}, // a longer interval of the user stays longer
		{time.Minute, 5 * time.Second, 5 * time.Second, quickLookEvery},
		{time.Minute, 5 * time.Second, quickLookWindow - time.Second, quickLookEvery},
		{time.Minute, 5 * time.Second, quickLookWindow, time.Minute},
		{10 * time.Second, 5 * time.Second, 5 * time.Second, 10 * time.Second}, // never slower than the user asked
	} {
		if got := offlineDelay(c.interval, c.off, c.seen); got != c.want {
			t.Errorf("offlineDelay(%v, %v, %v) = %v, want %v", c.interval, c.off, c.seen, got, c.want)
		}
	}
}

func TestLastSeenAtIsZeroUntilTheChannelIsSeen(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	if !ch.lastSeenAt().IsZero() {
		t.Fatal("a channel never seen has no last-seen time")
	}
	ch.UpdateOnlineStatus(true)
	if d := time.Since(ch.lastSeenAt()); d < 0 || d > 5*time.Second {
		t.Fatalf("last seen %v ago, want just now", d)
	}
}

// What the channel loop uses: right after a broadcast the channel asks again in seconds; a channel
// just resumed that was never (or long ago) on the air asks every interval, with no burst of checks.
func TestAChannelThatJustDroppedAsksAgainSoon(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	if got := ch.offlineWait(time.Minute, time.Now()); got != time.Minute {
		t.Fatalf("never seen on the air: %v, want one interval", got)
	}
	ch.UpdateOnlineStatus(true)
	ch.UpdateOnlineStatus(false) // the broadcast ended
	if got := ch.offlineWait(time.Minute, time.Now()); got != quickLookEvery {
		t.Fatalf("just dropped: %v, want %v", got, quickLookEvery)
	}
	ch.stateMu.Lock()
	ch.LastSeen = time.Now().Add(-30 * time.Minute).Unix()
	ch.stateMu.Unlock()
	if got := ch.offlineWait(time.Minute, time.Now().Add(-30*time.Minute)); got != 2*time.Minute {
		t.Fatalf("30 minutes off: %v, want two intervals", got)
	}
}

// A channel that drops again and again does not ask every 15 s each time: that would take the line
// from every other channel.
func TestAChannelThatKeepsDroppingGetsQuickLooksOncePerWhile(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Millisecond)
	ch.UpdateOnlineStatus(true)
	ch.UpdateOnlineStatus(false)
	if got := ch.offlineWait(time.Minute, time.Now()); got != quickLookEvery {
		t.Fatalf("first drop: %v, want %v", got, quickLookEvery)
	}
	if got := ch.offlineWait(time.Minute, time.Now()); got != quickLookEvery {
		t.Fatalf("the same drop asked again (message and delay both ask): %v, want %v", got, quickLookEvery)
	}
	ch.stateMu.Lock()
	ch.LastSeen += 90 // it came back and dropped again 90 s later
	ch.stateMu.Unlock()
	if got := ch.offlineWait(time.Minute, time.Now()); got != time.Minute {
		t.Fatalf("a second drop soon after: %v, want one interval", got)
	}
	ch.stateMu.Lock()
	ch.quickAt = time.Now().Add(-quickLookEpisodeGap - time.Second)
	ch.stateMu.Unlock()
	if got := ch.offlineWait(time.Minute, time.Now()); got != quickLookEvery {
		t.Fatalf("a drop long after the last set: %v, want %v", got, quickLookEvery)
	}
}
