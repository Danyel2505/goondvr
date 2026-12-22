package channel

import (
	"testing"
	"time"
)

// A channel that stays off the air asks less often, so the checks of the rest are not held back.
func TestAChannelOffForLongAsksLessOften(t *testing.T) {
	for _, c := range []struct {
		interval, off, want time.Duration
	}{
		{time.Minute, 0, time.Minute},
		{time.Minute, 19*time.Minute + 59*time.Second, time.Minute},
		{time.Minute, 20 * time.Minute, 2 * time.Minute},
		{time.Minute, 2*time.Hour - time.Second, 2 * time.Minute},
		{time.Minute, 2 * time.Hour, 3 * time.Minute},
		{time.Minute, 30 * time.Hour, 3 * time.Minute},
		{5 * time.Minute, 3 * time.Hour, 15 * time.Minute}, // a longer interval of the user stays longer
	} {
		if got := offlineDelay(c.interval, c.off); got != c.want {
			t.Errorf("offlineDelay(%v, %v) = %v, want %v", c.interval, c.off, got, c.want)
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
