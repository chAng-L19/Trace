package agent

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCompletionDiagnosticsDoNotScheduleModelTurns(t *testing.T) {
	for _, status := range []string{"completed", "running", "incomplete", "failed", "success"} {
		t.Run(status, func(t *testing.T) {
			s := Snapshot{Run: Run{ID: "legacy-feedback", RequireVerifiedCompletion: true, PromptHash: "frozen-prompt", Budget: Budget{MaxModelRequests: 1}}}
			resultValidationSource(t, &s, "proof", "exec", "exec", "observed-proof")
			addEvent(&s, "completion_deferred", "legacy feedback", map[string]any{"progress_fingerprint": "legacy"})
			addEvent(&s, "completion_stalled", "legacy stall", map[string]any{"progress_fingerprint": "legacy"})
			resultValidationClaim(t, &s, Result{Status: status, EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "observed-proof", EvidenceIDs: []string{"proof"}}}})
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var restored Snapshot
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			before := restored
			for i := 0; i < 3; i++ {
				if continueForEvidence(&restored) || restored.Run.Status != StatusCompleted || restored.Run.PauseReason != "" {
					t.Fatalf("diagnostics scheduled a model turn or pause: %+v", restored.Run)
				}
			}
			want := "incomplete"
			if status == "success" || status == "failed" {
				want = status
			}
			if restored.Result.Status != want || !reflect.DeepEqual(restored.Messages, before.Messages) || !reflect.DeepEqual(restored.Events, before.Events) || !reflect.DeepEqual(restored.Actions, before.Actions) || !reflect.DeepEqual(restored.Requests, before.Requests) || !reflect.DeepEqual(restored.Responses, before.Responses) || !reflect.DeepEqual(restored.Run, before.Run) {
				t.Fatalf("completion changed source records or the reported outcome: %+v", restored.Result)
			}
			if status == "completed" || status == "running" {
				resultValidationIssue(t, &restored, "invalid_result_status", "trace_result.status", "", -1, true)
			}
		})
	}
}

func TestCompletionWaitsForExecutionWithoutAudit(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*Snapshot)
		want Status
		wait bool
	}{
		{"active-worker", func(s *Snapshot) { s.Workers = []AgentWorker{{ID: "w", Status: "running", CleanupStatus: "pending"}} }, StatusRunning, true},
		{"starting-worker", func(s *Snapshot) { s.Workers = []AgentWorker{{ID: "w", Status: "starting", CleanupStatus: "pending"}} }, StatusCompleted, false},
		{"cancelling-worker", func(s *Snapshot) {
			s.Workers = []AgentWorker{{ID: "w", Status: "cancelling", CleanupStatus: "pending"}}
		}, StatusCompleted, false},
		{"worker-cleanup", func(s *Snapshot) { s.Workers = []AgentWorker{{ID: "w", Status: "failed", CleanupStatus: "uncertain"}} }, StatusCompleted, false},
		{"settled-uncertain-worker", func(s *Snapshot) {
			s.Workers = []AgentWorker{{ID: "w", Status: "uncertain", CleanupStatus: "completed"}}
		}, StatusCompleted, false},
		{"settled-paused-worker", func(s *Snapshot) { s.Workers = []AgentWorker{{ID: "w", Status: "paused", CleanupStatus: "completed"}} }, StatusCompleted, false},
		{"executor-ownership", func(s *Snapshot) {
			s.Actions = []Action{{Status: "uncertain", ResourceCleanupStatus: "completed", ExecutorOwnershipError: "executor still owns work"}}
		}, StatusCompleted, false},
		{"process-cleanup", func(s *Snapshot) { s.Actions = []Action{{Name: "exec", Adapter: "exec", Status: "uncertain"}} }, StatusCompleted, false},
		{"process-cleanup-error", func(s *Snapshot) {
			s.Actions = []Action{{Name: "exec", Adapter: "exec", Status: "completed", Result: &ToolResult{WorkerCleanupError: "process has not exited"}}}
		}, StatusCompleted, false},
		{"settled-uncertain-action", func(s *Snapshot) {
			s.Actions = []Action{{Name: "exec", Adapter: "exec", Status: "uncertain", ResourceCleanupStatus: "completed", Result: &ToolResult{Stdout: "unknown outcome"}}}
		}, StatusCompleted, false},
		{"pending-plan", func(s *Snapshot) { s.Plan.Tasks = []PlanTask{{ID: "todo", Status: "pending"}} }, StatusCompleted, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := Snapshot{Run: Run{Status: StatusCompleted, RequireVerifiedCompletion: true}, Messages: []Message{{Role: "assistant", Content: "Work remains uncertain."}}}
			test.edit(&s)
			before := s
			if got := continueForEvidence(&s); got != test.wait || s.Run.Status != test.want || s.Result.Status == "success" || s.Result.CleanupStatus != "unknown" {
				t.Fatalf("wait=%t run=%+v result=%+v", got, s.Run, s.Result)
			}
			if !reflect.DeepEqual(s.Messages, before.Messages) || !reflect.DeepEqual(s.Events, before.Events) || !reflect.DeepEqual(s.Actions, before.Actions) || !reflect.DeepEqual(s.Workers, before.Workers) || len(s.Requests) != 0 {
				t.Fatal("execution wait injected an audit, replayed work or changed ownership")
			}
		})
	}
}

func TestCompletionPlanDispositionRecordsFailure(t *testing.T) {
	s := Snapshot{Run: Run{Status: StatusCompleted}, Plan: PlanState{Tasks: []PlanTask{{ID: "closed", Status: "abandoned", DispositionReason: "required observation unavailable"}}}}
	if !continueForEvidence(&s) || s.Run.Status != StatusFailed || s.Run.Error == "" || s.Result.Status != "failed" || s.Result.TerminalReason != s.Run.Error {
		t.Fatalf("disposed plan lost its failure: run=%+v result=%+v", s.Run, s.Result)
	}
	if len(s.Messages) != 0 || len(s.Events) != 1 || s.Events[0].Type != "plan_failed" {
		t.Fatal("failure did not settle directly")
	}
}
