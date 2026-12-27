package service

import (
	"math/rand/v2"
	"time"
)

// backoff doubles the wait after every attempt, up to limit. Up to 20% is
// added at random, so items that failed together are not retried together.
func backoff(attempt int32, base, limit time.Duration) time.Duration {
	d := base
	for i := int32(1); i < attempt && d < limit; i++ {
		d *= 2
	}
	d = min(d, limit)
	return d + rand.N(d/5+1) //nolint:gosec // Jitter needs no secure randomness.
}
