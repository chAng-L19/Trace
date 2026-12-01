package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestReportPausePreservesAdmittedWorkerAndNextAction(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, depth := range []string{"parent", "ancestor"} {
			t.Run(backend+"/"+depth, func(t *testing.T) {
				entered, release, cancelled := make(chan struct{}), make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				path := filepath.Join(t.TempDir(), "existing-owner.txt")
				if err := os.WriteFile(path, []byte("same visit continued"), 0600); err != nil {
					t.Fatal(err)
				}
				calls := 0
				provider := settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					if calls == 1 {
						close(entered)
						select {
						case <-ctx.Done():
							close(cancelled)
							return ModelResponse{}, ctx.Err()
						case <-release:
						}
						args, err := json.Marshal(map[string]any{"path": path, "limit": 128})
						if err != nil {
							return ModelResponse{}, err
						}
						if !responsibilityHasTool(request, "read") {
							return ModelResponse{}, fmt.Errorf("read schema missing from admitted worker")
						}
						return ModelResponse{ToolCalls: []ToolCall{{ID: "after-pause", Name: "read", Arguments: string(args)}}, StopReason: "tool_calls"}, nil
					}
					if calls != 2 {
						return ModelResponse{}, fmt.Errorf("unexpected extra model request: %d", calls)
					}
					var evidenceID string
					for _, message := range request.Messages {
						if message.Role == "tool" && message.ToolCallID == "after-pause" {
							var result ToolResult
							if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
								return ModelResponse{}, err
							}
							evidenceID = result.EvidenceID
						}
					}
					if evidenceID == "" {
						return ModelResponse{}, fmt.Errorf("read receipt missing from follow-up provider request")
					}
					body, err := json.Marshal(map[string]Result{"trace_result": {Status: "success", Summary: "Read completed from the existing owner.", EvidenceIDs: []string{evidenceID}, CleanupStatus: "unknown"}})
					if err != nil {
						return ModelResponse{}, err
					}
					return ModelResponse{Content: string(body), StopReason: "stop"}, nil
				})
				a, store := treeCapacityAgent(t, backend, provider)
				defer func() {
					unblock()
					if err := a.CloseMCP(); err != nil {
						t.Error(err)
					}
				}()
				rootID := createTestRun(t, a)
				if _, err := a.SetPlanCapacity(rootID, 2); err != nil {
					t.Fatal(err)
				}
				parentID := rootID
				if depth == "ancestor" {
					if _, err := a.SetPlan(rootID, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					var middle AgentWorker
					a, middle = capacityFixtureChild(t, a, rootID, "0")
					parentID = middle.RunID
				}
				if _, err := a.SetPlan(parentID, []PlanTask{{ID: "work", Goal: "read existing owner file"}, {ID: "new", Goal: "must wait for report pause"}}); err != nil {
					t.Fatal(err)
				}
				w, err := a.DispatchTask(context.Background(), parentID, "work")
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("worker never reached provider barrier")
				}
				if _, err := store.Update(rootID, func(s *Snapshot) error {
					s.Run.Status = StatusPaused
					s.Run.PauseReason = "child_report_delivery_pending"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				until := time.Now().Add(5 * time.Second)
				if _, err := store.Update(parentID, func(s *Snapshot) error { s.Plan.Tasks[0].LeaseUntil = until; return nil }); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					s, err := store.Observe(parentID)
					if err != nil {
						t.Fatal(err)
					}
					if s.Plan.Tasks[0].LeaseUntil.After(until.Add(10 * time.Second)) {
						break
					}
					select {
					case <-cancelled:
						t.Fatal("report pause cancelled the admitted provider request")
					default:
					}
					if time.Now().After(deadline) {
						t.Fatal("active visit did not renew through report pause")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if _, err := a.DispatchTask(context.Background(), parentID, "new"); err == nil {
					t.Fatal("report pause admitted a new worker")
				}
				unblock()
				finished := make(chan struct{})
				go func() { a.workers.wg.Wait(); close(finished) }()
				select {
				case <-finished:
				case <-time.After(8 * time.Second):
					t.Fatal("admitted worker did not settle after provider release")
				}
				child, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if child.Run.Status != StatusCompleted || child.Run.PauseReason == "parent_pause" || calls != 2 || len(child.Actions) != 1 || child.Actions[0].Status != "completed" || child.Actions[0].ExecutorOwnershipError != "" || child.Actions[0].Result == nil || child.Actions[0].Result.OutcomeUncertain || child.WorkerSettlement == nil || child.WorkerSettlement.Visit != w.Visit || child.WorkerSettlement.CleanupStatus != "completed" {
					t.Fatalf("delivery pause interrupted existing owner: run=%+v actions=%+v settlement=%+v calls=%d", child.Run, child.Actions, child.WorkerSettlement, calls)
				}
				parent, err := store.Load(parentID)
				if err != nil {
					t.Fatal(err)
				}
				if len(parent.Workers) != 1 || parent.Workers[0].Visit != w.Visit || parent.Workers[0].Status != "completed" || parent.Plan.Tasks[1].Started {
					t.Fatalf("delivery pause changed visits or admitted new work: %+v", parent.Plan)
				}
				paused, err := store.Load(rootID)
				if err != nil || !waitingForChildReports(paused.Run) {
					t.Fatalf("worker implicitly resumed parent: %+v %v", paused.Run, err)
				}
			})
		}
	}
}
