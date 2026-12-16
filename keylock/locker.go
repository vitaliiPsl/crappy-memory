package keylock

import (
	"context"
	"sync"
)

type Locker struct {
	active sync.Map
}

func New() *Locker {
	return &Locker{}
}

// With serializes calls for the same key. Cancellation stops a waiter before run starts.
func (l *Locker) With(ctx context.Context, key string, run func() error) error {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		active, busy := l.active.LoadOrStore(key, done)
		if !busy {
			defer close(done)
			defer l.active.Delete(key)

			return run()
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-active.(chan struct{}):
		}
	}
}
