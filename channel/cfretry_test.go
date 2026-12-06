package channel

import (
	"testing"
	"time"
)

func TestCFRetryDelayGrowsUpToTheInterval(t *testing.T) {
	for _, c := range []struct {
		n    int
		want time.Duration
	}{{0, 30 * time.Second}, {1, 30 * time.Second}, {2, time.Minute}, {3, 2 * time.Minute}, {4, 4 * time.Minute}, {5, 5 * time.Minute}, {50, 5 * time.Minute}} {
		if got := cfRetryDelay(c.n, 5*time.Minute); got != c.want {
			t.Errorf("block %d: %v, want %v", c.n, got, c.want)
		}
	}
	if got := cfRetryDelay(9, 10*time.Second); got != 30*time.Second {
		t.Errorf("a short interval still waits 30 s: %v", got)
	}
}
