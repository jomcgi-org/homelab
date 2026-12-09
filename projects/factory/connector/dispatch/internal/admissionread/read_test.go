package admissionread

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestAdmissionReadDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 2 * time.Second
		start := time.Now()
		for range 3 {
			err := Do(t.Context(), timeout, func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok || !deadline.Equal(time.Now().Add(timeout)) {
					t.Fatalf("unexpected read deadline %v", deadline)
				}
				time.Sleep(800 * time.Millisecond)
				return ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if time.Since(start) <= timeout {
			t.Fatal("reads did not outlast a single request timeout")
		}
	})
}
