package keylock_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/vitaliipsl/crappy-memory/keylock"
)

func TestLockerCancelsWaitingCalls(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		locks := keylock.New()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		err := locks.With(t.Context(), "a", func() error {
			waiting := make(chan error, 1)

			go func() {
				waiting <- locks.With(ctx, "a", func() error {
					return errors.New("waiter entered the critical section")
				})
			}()

			synctest.Wait()
			cancel()

			return <-waiting
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting call = %v, want cancellation", err)
		}

		if err := locks.With(t.Context(), "a", func() error { return nil }); err != nil {
			t.Fatalf("reuse after cancellation: %v", err)
		}
	})
}
