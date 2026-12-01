package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestCloseAfterDrainKeepsUnfinishedResources(t *testing.T) {
	for _, blocked := range []string{"producer", "worker"} {
		t.Run(blocked, func(t *testing.T) {
			a, _ := newTestAgent(t, successProvider{})
			worker, finish, err := a.workers.begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(finish)
			t.Cleanup(release)
			drained := make(chan struct{})
			want := context.DeadlineExceeded
			if blocked == "producer" {
				expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				err = a.CloseAfterDrain(expired, drained)
			} else {
				close(drained)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- a.CloseAfterDrain(ctx, drained) }()
				select {
				case <-worker.Done(): // StopWorkers has started, but release still owns the worker.
				case <-time.After(3 * time.Second):
					t.Fatal("worker was not stopped after producers drained")
				}
				cancel()
				select {
				case err = <-result:
				case <-time.After(3 * time.Second):
					t.Fatal("worker wait ignored the caller's context")
				}
				want = context.Canceled
			}
			if !errors.Is(err, want) || !a.HasActiveWorkers() || a.mcpState.finished {
				t.Fatal("expired drain reported completion or dropped the outstanding owner")
			}
			if blocked == "producer" {
				close(drained)
			}
			release()
			if err := a.CloseAfterDrain(context.Background(), drained); err != nil || !a.mcpState.finished {
				t.Fatalf("drained cleanup did not converge: %v", err)
			}
		})
	}
}
