package agent

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func workerPhaseFixture(t *testing.T, backend string, provider Provider) (*Agent, string, string) {
	t.Helper()
	a, _ := treeCapacityAgent(t, backend, provider)
	root := createTestRun(t, a)
	if _, err := a.SetPlan(root, capacityTasks(1)); err != nil {
		t.Fatal(err)
	}
	local, w := capacityFixtureChild(t, a, root, "0")
	return local, root, w.RunID
}

func requireWorkerTreePhase(t *testing.T, store *Store, root, child, phase string) WorkerActivity {
	t.Helper()
	direct, nodes := treeRows(t, store, root)
	if len(direct) != 1 || !direct[0].Available || direct[0].RunID != child ||
		len(nodes) == 0 || !nodes[0].Available || nodes[0].SourceRunID != child || nodes[0].Phase != phase || nodes[0].WaitingForWorkers {
		t.Fatalf("want child %s phase %s, direct=%+v tree=%+v", child, phase, direct, nodes)
	}
	return direct[0]
}

func TestWorkerTreePhaseAfterMissingArchiveRecovery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, root, child := workerPhaseFixture(t, backend, &scriptedProvider{})
			call := ToolCall{ID: "saved", Name: "skills_list", Arguments: `{}`}
			updateTreeRun(t, a.store, child, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Messages = append(s.Messages, Message{Role: "user", Content: s.Run.Goal}, Message{Role: "assistant", ToolCalls: []ToolCall{call}})
			})
			ctx := context.Background()
			before, err := a.executeAction(context.WithValue(ctx, piDeferredResultKey{}, true), child, call.ID, "builtin", nil, func() ToolResult {
				return ToolResult{Stdout: "saved result"}
			})
			if err != nil || len(before.Requests) != 0 || len(before.Actions) != 1 || before.Actions[0].Status != "result_ready" || len(pendingToolCalls(&before)) != 1 {
				t.Fatalf("missing deferred action: %+v err=%v", before.Actions, err)
			}
			ready := requireWorkerTreePhase(t, a.store, root, child, "result_ready")
			loop := piTurns{a: a, id: child}
			if turn, err := loop.Recover(ctx); err != nil || turn != nil {
				t.Fatalf("missing archive scheduled another turn: %+v err=%v", turn, err)
			}
			if err := loop.Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			row := requireWorkerTreePhase(t, a.store, root, child, "model")
			if row.Phase != "tool" || row.RequestID != loop.request.ID || !slices.Equal(row.Tools, []string{call.Name}) ||
				row.CallTotal != 1 || len(row.Calls) != 1 || row.Calls[0].Status != "result_ready" || !reflect.DeepEqual(row.Calls, ready.Calls) {
				t.Fatalf("recovery changed the direct activity contract: %+v", row)
			}
			after, err := a.store.Load(child)
			if err != nil {
				t.Fatal(err)
			}
			if after.Run.Status != StatusRunning || len(after.Requests) != 1 || after.Requests[0].ID != loop.request.ID || len(after.Responses) != 0 ||
				len(pendingToolCalls(&after)) != 0 || !reflect.DeepEqual(after.Actions, before.Actions) || len(after.Evidence) != 1 ||
				after.Evidence[0].Type != "runtime_observation" || after.Evidence[0].CallID != call.ID || after.Evidence[0].Verification != "unverified" ||
				!strings.Contains(after.Evidence[0].Content, "saved result") {
				t.Fatalf("recovery lost observation or rewrote history: actions=%+v evidence=%+v", after.Actions, after.Evidence)
			}
		})
	}
}

func TestWorkerTreePhaseDeferredBatch(t *testing.T) {
	calls := []ToolCall{{ID: "first", Name: "skills_list", Arguments: `{}`}, {ID: "second", Name: "tool_search", Arguments: `{}`}}
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, root, child := workerPhaseFixture(t, backend, manualProvider(calls...))
			waitTestRun(t, a, child)
			ctx := context.WithValue(context.Background(), piDeferredResultKey{}, true)
			for i, call := range calls {
				snap, err := a.executeAction(ctx, child, call.ID, "builtin", nil, func() ToolResult {
					// The second intent is durable here, but its result is not.
					if i == 1 {
						row := requireWorkerTreePhase(t, a.store, root, child, "tool")
						if len(row.Calls) != 2 || row.Calls[0].Status != "started" || row.Calls[1].Status != "result_ready" {
							t.Fatalf("expected mixed batch: %+v", row.Calls)
						}
					}
					return ToolResult{Stdout: call.ID}
				})
				if err != nil || len(snap.Actions) != i+1 || snap.Actions[i].Status != "result_ready" {
					t.Fatalf("deferred action %s: %+v err=%v", call.ID, snap.Actions, err)
				}
				requireWorkerTreePhase(t, a.store, root, child, "result_ready")
			}
			for i, call := range calls {
				if i > 0 {
					requireWorkerTreePhase(t, a.store, root, child, "result_ready")
				}
				if _, err := a.store.Update(child, func(s *Snapshot) error {
					settled, err := settleReadyPiResult(s, call.ID)
					if err == nil && !settled {
						t.Errorf("result %s was not committed", call.ID)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			next, err := a.preparePiRequest(context.Background(), child)
			if err != nil {
				t.Fatal(err)
			}
			row := requireWorkerTreePhase(t, a.store, root, child, "model")
			if row.Phase != "model" || row.RequestID != next.ID || len(row.Tools) != 0 || len(row.Calls) != 1 || row.Calls[0].Status != "completed" {
				t.Fatalf("committed results still reported pending: %+v", row)
			}
		})
	}
}

func TestWorkerTreePhaseReusedCallID(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, _ := progressTreeFixture(t, backend)
			call := ToolCall{ID: "same", Name: "skills_list", Arguments: `{}`}
			updateTreeRun(t, s, child, func(v *Snapshot) {
				v.Run.Status = StatusWaitingTool
				v.Requests = []ModelRequest{{ID: "old"}, {ID: "new"}}
				v.Responses = []ResponseRecord{{RequestID: "old"}, {RequestID: "new"}}
				v.Messages = []Message{
					{Role: "assistant", RequestID: "old", ToolCalls: []ToolCall{call}},
					{Role: "tool", ToolCallID: call.ID},
					{Role: "assistant", RequestID: "new", ToolCalls: []ToolCall{call, {ID: "other", Name: "tool_search", Arguments: `{}`}}},
				}
				v.Actions = []Action{{RequestID: "old", CallID: call.ID, Name: call.Name, Arguments: call.Arguments, Status: "result_ready", Result: &ToolResult{Stdout: "old"}}}
			})
			requireWorkerTreePhase(t, s, root, child, "waiting_tool")
			updateTreeRun(t, s, child, func(v *Snapshot) {
				v.Actions = append(v.Actions, Action{RequestID: "new", CallID: call.ID, Name: call.Name, Arguments: call.Arguments, Status: "result_ready", Result: &ToolResult{Stdout: "new"}})
			})
			requireWorkerTreePhase(t, s, root, child, "result_ready")
			after, err := s.Update(child, func(v *Snapshot) error {
				_, err := appendHistoricalToolObservation(v, call, "diagnostic")
				return err
			})
			if err != nil || len(pendingToolCalls(&after)) != 1 || after.Run.Status != StatusWaitingTool || len(after.Evidence) != 1 || after.Evidence[0].RequestID != "new" {
				t.Fatalf("wrong batch closed: %+v err=%v", after.Evidence, err)
			}
			row := requireWorkerTreePhase(t, s, root, child, "waiting_tool")
			if row.Phase != "tool" || len(row.Tools) != 2 || len(row.Calls) != 2 || row.Calls[0].RequestID != "new" || row.Calls[1].RequestID != "old" {
				t.Fatalf("direct history collapsed across requests: %+v", row)
			}
		})
	}
}

func TestWorkerTreePhaseInactiveWithReadyResult(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			s, root, child, _ := progressTreeFixture(t, backend)
			for _, status := range []Status{StatusPaused, StatusCancelled, StatusFailed, StatusCompleted} {
				updateTreeRun(t, s, child, func(v *Snapshot) {
					v.Run.Status = status
					v.Requests = []ModelRequest{{ID: "r"}}
					v.Messages = []Message{{Role: "assistant", RequestID: "r", ToolCalls: []ToolCall{{ID: "c", Name: "worker_wait"}}}}
					v.Actions = []Action{{RequestID: "r", CallID: "c", Name: "worker_wait", Status: "result_ready"}}
				})
				row := requireWorkerTreePhase(t, s, root, child, string(status))
				if row.Phase != string(status) || len(row.Tools) != 0 || len(row.Calls) != 1 || row.Calls[0].Status != "result_ready" {
					t.Fatalf("inactive direct activity: %+v", row)
				}
			}
		})
	}
}
