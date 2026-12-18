package agent

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestContinuedDispatchToolReturnDrainsOnlyReservedWork(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, outcome := range []string{"normal", "uncertain", "cleanup", "interrupted"} {
			for _, phase := range []string{"claim", "register"} {
				t.Run(backend+"/"+outcome+"/"+phase, func(t *testing.T) {
					a, store := treeCapacityAgent(t, backend, successProvider{})
					id := createTestRun(t, a)
					if _, err := a.SetPlan(id, []PlanTask{{ID: "first", Goal: "review document"}, {ID: "second", Goal: "review appendix"}}); err != nil {
						t.Fatal(err)
					}
					if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
						t.Fatal(err)
					}
					call := ToolCall{ID: "foreground", Name: ownershipMCPTool(t, a), Arguments: "{}"}
					responsibilityPending(t, a, id, call)
					unlock, err := store.AcquireRunLock(id)
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
					queued := make(chan context.Context, 1)
					var registration sync.Once
					qualification := make(chan struct{})
					var qualified sync.Once
					allowQualification := func() { qualified.Do(func() { close(qualification) }) }
					defer allowQualification()
					var claimCtx context.Context
					a.beforeDispatchClaim = func(ctx context.Context, runID string) {
						if runID == id {
							claimCtx = ctx
							if phase == "claim" {
								queued <- ctx
								<-qualification
							}
						}
					}
					a.beforeDispatchRegistration = func(ctx context.Context, runID string) {
						if runID == id && phase == "register" {
							registration.Do(func() { store.mu.Lock(); queued <- ctx })
						}
					}
					release := make(chan struct{})
					var released sync.Once
					finishTool := func() { released.Do(func() { close(release) }) }
					defer finishTool()
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					t.Cleanup(func() {
						cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
						defer stop()
						if err := a.StopWorkers(cleanup); err != nil {
							t.Error(err)
						}
					})
					done := make(chan error, 1)
					go func() {
						_, err := a.executeAction(ctx, id, call.ID, "mcp", nil, func() ToolResult {
							select {
							case <-release:
							case <-ctx.Done():
							}
							result := ToolResult{Stdout: "one original result", Interrupted: outcome == "interrupted"}
							if outcome == "uncertain" {
								result.OutcomeUncertain = true
							}
							if outcome == "cleanup" {
								result.WorkerCleanupError = "cleanup fixture"
							}
							return result
						})
						done <- err
					}()
					var registrationCtx context.Context
					select {
					case registrationCtx = <-queued:
					case <-ctx.Done():
						t.Fatal("registration not reached")
					}
					held := phase == "register"
					defer func() {
						if held {
							store.mu.Unlock()
						}
					}()
					// Claim admission must stop even when the Store writer is blocked.
					finishTool()
					select {
					case <-claimCtx.Done():
					case <-time.After(3 * time.Second):
						t.Fatal("tool-return cancellation waits behind the Store writer")
					}
					drain := outcome == "normal" && phase == "register"
					if (registrationCtx.Err() == nil) != drain {
						t.Fatalf("unexpected preparation lifetime: %v", registrationCtx.Err())
					}
					if held {
						store.mu.Unlock()
						held = false
					}
					allowQualification()
					select {
					case err = <-done:
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatal("tool result did not settle")
					}
					snap, err := store.Load(id)
					if err != nil {
						t.Fatal(err)
					}
					if len(snap.Actions) != 1 || snap.Actions[0].Result == nil || snap.Actions[0].Result.Stdout != "one original result" {
						t.Fatalf("worker published or original result lost: workers=%d actions=%+v", len(snap.Workers), snap.Actions)
					}
					receipts := 0
					for _, message := range snap.Messages {
						if message.Role == "tool" && message.ToolCallID == call.ID {
							receipts++
						}
					}
					if receipts != 1 {
						t.Fatalf("foreground settled %d times", receipts)
					}
					if (snap.Actions[0].Status == "uncertain") != (outcome == "uncertain") {
						t.Fatal("tool outcome changed")
					}
					for _, event := range snap.Events {
						if phase == "claim" && event.Type == "task_claimed" {
							t.Fatal("cancelled claim was durably published")
						}
						if !drain && event.Type == "worker_started" {
							t.Fatal("queued registration started after tool return")
						}
					}
					second, _ := planTask(&snap, "second")
					if second.Started || second.WorkerID != "" || second.ChildRunID != "" {
						t.Fatal("second task claimed after tool return")
					}
					first, _ := planTask(&snap, "first")
					if drain {
						if len(snap.Workers) != 1 || first.DispatchPhase != "" || first.WorkerID != snap.Workers[0].ID || first.ChildRunID != snap.Workers[0].RunID {
							t.Fatalf("reserved worker lost or duplicated: %+v %+v", first, snap.Workers)
						}
						return
					}
					if len(snap.Workers) != 0 || first.Status != "pending" || first.DispatchPhase != "" || first.ChildRunID != "" {
						t.Fatalf("preparation not retired: %+v", first)
					}
					if phase == "claim" {
						if first.Started {
							t.Fatal("cancelled qualification marked task started")
						}
						runs, err := store.List()
						if err != nil || len(runs) != 1 {
							t.Fatalf("cancelled qualification created child: runs=%d err=%v", len(runs), err)
						}
					}
				})
			}
		}
	}
}

func TestContinuedDispatchPublishedWorkerKeepsLifetime(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer finish()
			provider := settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
				entered <- ctx
				select {
				case <-release:
					return successProvider{}.Complete(ctx, request)
				case <-ctx.Done():
					return ModelResponse{}, ctx.Err()
				}
			})
			a, store := treeCapacityAgent(t, backend, provider)
			id := createTestRun(t, a)
			if _, err := a.SetPlan(id, []PlanTask{{ID: "published", Goal: "review document"}}); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "foreground", Name: ownershipMCPTool(t, a), Arguments: "{}"}
			responsibilityPending(t, a, id, call)
			unlock, err := store.AcquireRunLock(id)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			t.Cleanup(func() {
				finish()
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := a.StopWorkers(cleanup); err != nil {
					t.Error(err)
				}
			})
			var childCtx context.Context
			_, err = a.executeAction(ctx, id, call.ID, "mcp", nil, func() ToolResult {
				select {
				case childCtx = <-entered:
				case <-ctx.Done():
					t.Error("published worker did not enter provider")
				}
				return ToolResult{Stdout: "foreground finished"}
			})
			if err != nil || childCtx == nil {
				t.Fatal("foreground failed", err)
			}
			select {
			case <-childCtx.Done():
				t.Fatal("tool return cancelled an already published worker")
			default:
			}
			finish()
			if _, err := waitAllTestWorkers(a, ctx, id, 5); err != nil {
				t.Fatal(err)
			}
		})
	}
}
