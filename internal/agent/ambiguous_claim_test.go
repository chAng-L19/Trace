package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRootClaimRejectsAmbiguousExecution(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, expired := range []bool{false, true} {
			state := "valid"
			if expired {
				state = "expired"
			}
			t.Run(backend+"/"+state, func(t *testing.T) {
				a, store := treeCapacityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				if _, err := a.SetPlanCapacity(id, 2); err != nil {
					t.Fatal(err)
				}
				if _, err := a.SetPlan(id, capacityTasks(2)); err != nil {
					t.Fatal(err)
				}
				for _, taskID := range []string{"0", "1"} {
					if _, err := a.ClaimTask(id, taskID, "manual-"+taskID, 60); err != nil {
						t.Fatal(err)
					}
				}
				if expired {
					if _, err := store.Update(id, func(s *Snapshot) error {
						for i := range s.Plan.Tasks {
							s.Plan.Tasks[i].LeaseUntil = time.Now().Add(-time.Minute)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				call := ToolCall{ID: "ambiguous", Name: "read", Arguments: `{"path":"fixture"}`}
				responsibilityPending(t, a, id, call)
				sent := 0
				_, err := a.executeAction(context.Background(), id, call.ID, "builtin", nil, func() ToolResult { sent++; return ToolResult{Stdout: "unowned"} })
				var busy *ExecutionIsolationError
				if !errors.As(err, &busy) || sent != 0 {
					t.Fatalf("ambiguous execution entered adapter: sent=%d err=%v", sent, err)
				}
				s, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				if len(s.Actions) != 0 || len(s.Evidence) != 0 || len(pendingToolCalls(&s)) != 1 {
					t.Fatal("rejected execution changed intent, evidence or pending input")
				}
				if _, err := store.Update(id, func(s *Snapshot) error {
					owners, err := a.executorOwnershipLocked(s, true)
					if err != nil || len(owners) != 1 || owners[0].TaskID != "" {
						t.Fatalf("claim control cannot resolve ambiguity: %+v %v", owners, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if expired {
					return
				}
				if _, err := a.CompleteTask(id, "1", "manual-1", "completed", nil); err != nil {
					t.Fatal(err)
				}
				if _, err := a.ClaimTask(id, "0", "manual-0", 3600); err != nil {
					t.Fatal(err)
				}
				s, err = a.executeAction(context.Background(), id, call.ID, "builtin", nil, func() ToolResult { sent++; return ToolResult{Stdout: "owned"} })
				if err != nil || sent != 1 || len(s.Actions) != 1 || s.Actions[0].PlanTaskID != "0" || s.Actions[0].Status != "completed" {
					t.Fatalf("unique renewed owner lost execution: %+v sent=%d err=%v", s.Actions, sent, err)
				}
			})
		}
	}
}
