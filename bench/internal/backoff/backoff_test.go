package backoff

import (
	"testing"
	"time"
)

func TestPauseDoublesUpToTheLimit(t *testing.T) {
	for attempts, want := range []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if attempts == 0 {
			continue
		}
		if got := Pause(time.Second, 5*time.Second, attempts); got != want {
			t.Errorf("Pause after %d attempts = %s, want %s", attempts, got, want)
		}
	}
}
