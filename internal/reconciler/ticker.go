package reconciler

import (
	"context"
	"time"
)

func timeTicker(ctx context.Context, interval time.Duration) <-chan time.Time {
	ch := make(chan time.Time)
	go func() {
		defer close(ch)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-timer.C:
				ch <- t
				timer.Reset(interval)
			}
		}
	}()
	return ch
}
