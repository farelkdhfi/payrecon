package worker

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"
)

var discard = slog.New(slog.DiscardHandler)

func TestRunFinishesCurrentItem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		started, finished := 0, 0
		Run(ctx, discard, 10*time.Second, Job{Interval: time.Second, Run: func(ctx context.Context) (bool, error) {
			started++
			cancel()
			select {
			case <-time.After(5 * time.Second):
				finished++
			case <-ctx.Done():
			}
			return true, nil
		}})
		if started != 1 || finished != 1 {
			t.Errorf("started %d and finished %d items, want 1 of each", started, finished)
		}
	})
}

func TestRunCancelsItemsAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		Run(ctx, discard, 10*time.Second, Job{Interval: time.Second, Run: func(ctx context.Context) (bool, error) {
			cancel()
			<-ctx.Done()
			return true, ctx.Err()
		}})
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("stopped after %s, want 10s", took)
		}
	})
}

func TestLoopSurvivesErrorsAndPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		start := time.Now()
		Run(ctx, discard, time.Second, Job{Interval: time.Second, Run: func(context.Context) (bool, error) {
			calls++
			switch calls {
			case 1:
				return true, errors.New("boom")
			case 2:
				panic("boom")
			case 3:
				return true, nil // More work may be due, so there is no wait.
			}
			cancel()
			return false, nil
		}})
		if took := time.Since(start); calls != 4 || took != 2*time.Second {
			t.Errorf("made %d calls in %s, want 4 in 2s", calls, took)
		}
	})
}
