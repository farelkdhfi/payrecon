package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/farelkdhfi/payrecon/internal/mayar"
)

// throttle limits background reads. Mayar allows 50 requests per minute for
// each API key, so 30 for the worker leaves room for new invoices. The limit
// applies to one process, so running several instances needs a lower value.
type throttle struct {
	limiter *rate.Limiter

	mu          sync.Mutex
	pausedUntil time.Time
}

func newThrottle() *throttle {
	return &throttle{limiter: rate.NewLimiter(rate.Every(2*time.Second), 10)}
}

// wait blocks until a request is allowed. While Mayar's rate limit is active
// it returns a RateLimitError at once, so no request is wasted.
func (t *throttle) wait(ctx context.Context) error {
	t.mu.Lock()
	left := time.Until(t.pausedUntil)
	t.mu.Unlock()
	if left > 0 {
		return &mayar.RateLimitError{RetryAfter: left}
	}
	return t.limiter.Wait(ctx)
}

// observe starts a pause when err is a RateLimitError.
func (t *throttle) observe(err error) {
	if limited, ok := errors.AsType[*mayar.RateLimitError](err); ok {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.pausedUntil = time.Now().Add(limited.RetryAfter)
	}
}
