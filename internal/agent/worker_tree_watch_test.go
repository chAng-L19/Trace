package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWorkerTreeCommitSignal(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, _, leaf := progressTreeFixture(t, backend)
			ctx := context.Background()
			watch, err := s.WatchWorkerTree(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			defer watch.Close()
			// A model subscribing after the board still has its own cursor.
			model, stop := s.SubscribeScheduling(leaf)
			defer stop()
			if err := s.AppendEvents(leaf, []Event{{Type: "model_stream"}}); err != nil {
				t.Fatal(err)
			}
			assertSchedulingQuiet(t, model)
			assertSchedulingQuiet(t, watch.Changes())
			// The Store sends the hint synchronously after publication and before
			// Update returns. These observations bracket that point; neither is a
			// disk commit timestamp or an end-to-end browser measurement.
			for i := 0; i < 3; i++ {
				start := time.Now()
				_, err := s.Update(leaf, func(v *Snapshot) error {
					assertSchedulingQuiet(t, watch.Changes())
					addEvent(v, "tool_result", "ordinary", nil)
					return nil
				})
				returned := time.Now()
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-watch.Changes():
					observed := time.Now()
					t.Logf("worker_tree backend=%s sample=%d update_start_to_observed=%s update_return_to_observed=%s ready_at_return=true", backend, i+1, observed.Sub(start), observed.Sub(returned))
				default:
					t.Fatal("grandchild commit returned without display hint")
				}
				assertSchedulingQuiet(t, model)
				if changed, err := watch.Refresh(ctx); err != nil || !changed {
					t.Fatalf("committed generation not visible: changed=%v err=%v", changed, err)
				}
			}
			// User-visible hints are lossy and coalesced, unlike durable state.
			for _, event := range []string{"action_started", "tool_result", "worker_message"} {
				if err := s.AppendEvents(leaf, []Event{{Type: event}}); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-watch.Changes():
			default:
				t.Fatal("missing coalesced display hint")
			}
			assertSchedulingQuiet(t, watch.Changes())
			select {
			case <-model:
			default:
				t.Fatal("display reader consumed model notification")
			}
			stop()
			if err := s.AppendEvents(leaf, []Event{{Type: "model_request"}}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-watch.Changes():
			default:
				t.Fatal("model unsubscribe detached display reader")
			}
		})
	}
}

func TestWorkerTreeWatchLifecycle(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, leaf := progressTreeFixture(t, backend)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			watch, err := s.WatchWorkerTree(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			defer watch.Close()
			refresh := func(want bool) {
				t.Helper()
				if got, err := watch.Refresh(ctx); err != nil || got != want {
					t.Fatalf("changed=%v, want %v, err=%v", got, want, err)
				}
			}
			refresh(false)
			other, err := NewStore(s.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := other.Close(); err != nil {
					t.Error(err)
				}
			})
			updateTreeRun(t, other, leaf, func(v *Snapshot) { v.Run.Status = StatusCancelled })
			assertSchedulingQuiet(t, watch.Changes())
			refresh(true) // Existing SSE heartbeat checks cross-Store generations.
			refresh(false)
			updateTreeRun(t, s, child, func(v *Snapshot) { v.Workers = nil })
			select {
			case <-watch.Changes():
			default:
				t.Fatal("registration edit did not invalidate the tree")
			}
			refresh(true)
			if err := s.AppendEvents(leaf, []Event{{Type: "run_completed"}}); err != nil {
				t.Fatal(err)
			}
			assertSchedulingQuiet(t, watch.Changes())
			updateTreeRun(t, s, child, func(v *Snapshot) {
				v.Workers = []AgentWorker{{ID: "w", TaskID: "t", RunID: leaf, Visit: 3}}
			})
			select {
			case <-watch.Changes():
			default:
				t.Fatal("new registration invisible")
			}
			refresh(true)
			second, err := s.WatchWorkerTree(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close()
			model, stop := s.SubscribeScheduling(leaf)
			defer stop()
			watch.Close()
			if err := s.AppendEvents(leaf, []Event{{Type: "worker_message"}}); err != nil {
				t.Fatal(err)
			}
			assertSchedulingQuiet(t, watch.Changes())
			select {
			case <-second.Changes():
			default:
				t.Fatal("disconnect removed another display listener")
			}
			second.Close()
			select {
			case <-model:
			default:
				t.Fatal("display disconnect removed model signal")
			}
			stop()
			cancel()
			if _, err := s.WatchWorkerTree(ctx, root); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if len(s.scheduling) != 0 || len(s.eventReaders) != 0 {
				t.Fatal("watcher leaked registrations or pinned event views")
			}
		})
	}
}
