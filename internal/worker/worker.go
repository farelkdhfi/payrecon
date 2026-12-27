// Package worker runs background jobs until it is told to stop.
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// itemTimeout is shorter than the two-minute lease on claimed rows, so no
// other worker can pick up an item that is still being handled.
const itemTimeout = time.Minute

// Job handles one item per call and returns false when there was none.
type Job struct {
	Name     string
	Interval time.Duration // Wait time when there is nothing to do.
	Run      func(ctx context.Context) (worked bool, err error)
}

// Run executes every job in its own loop. When ctx is canceled no new item is
// started, and running items get up to shutdownTimeout to finish.
func Run(ctx context.Context, log *slog.Logger, shutdownTimeout time.Duration, jobs ...Job) {
	itemCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(shutdownTimeout, cancel) })
	defer stop()

	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(func() { loop(ctx, itemCtx, log, job) })
	}
	wg.Wait()
	log.Info("worker stopped")
}

func loop(ctx, itemCtx context.Context, log *slog.Logger, job Job) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// Work through everything that is due before waiting again.
		for ctx.Err() == nil {
			worked, err := runItem(itemCtx, job)
			if err != nil {
				log.Error("job failed", "job", job.Name, "error", err)
			}
			if err != nil || !worked {
				break
			}
		}
		timer.Reset(job.Interval)
	}
}

// runItem turns a panic into an error, so one bad item cannot stop the service.
func runItem(ctx context.Context, job Job) (worked bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, itemTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return job.Run(ctx)
}
