// Package backoff is the pause between retries that bench's HTTP clients share.
package backoff

import "time"

// Pause is initial doubled for every attempt already made after the first,
// capped at limit: initial, 2×initial, 4×initial, … limit.
func Pause(initial, limit time.Duration, attemptsMade int) time.Duration {
	pause := initial
	for range attemptsMade - 1 {
		pause *= 2
		if pause >= limit {
			return limit
		}
	}
	return min(pause, limit)
}
