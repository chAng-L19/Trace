package agent

import (
	"context"
	"testing"
)

func TestAutonomousCompletionStopsWithoutDeclaredChecks(t *testing.T) {
	for _, reply := range []string{"Partial progress; stopping here.", `{"trace_result":{"status":"success","summary":"unsupported success"}}`, `{"trace_result":{"status":"incomplete","summary":"partial work"}}`} {
		t.Run(reply, func(t *testing.T) {
			p := &scriptedProvider{responses: []ModelResponse{{Content: reply}}}
			a, store := newTestAgent(t, p)
			a.SetRequireVerifiedCompletion(true)
			id := createTestRun(t, a)
			s, err := a.Run(context.Background(), id)
			if err != nil || len(s.Requests) != 1 || s.Run.Status != StatusCompleted || s.Result.Status != "incomplete" || len(s.Actions) != 0 {
				t.Fatalf("completion forced another evidence turn or fabricated success: run=%+v result=%+v err=%v", s.Run, s.Result, err)
			}
			saved, err := store.Load(id)
			if err != nil || !saved.Run.RequireVerifiedCompletion || saved.Result.Status != "incomplete" {
				t.Fatalf("saved policy/outcome changed: %+v %v", saved.Run, err)
			}
		})
	}
}

func TestAutonomousCompletionCompletedResumeRetainsPolicyWithoutNewTurn(t *testing.T) {
	p := &scriptedProvider{responses: []ModelResponse{{Content: "Partial progress."}}}
	a, store := newTestAgent(t, p)
	a.SetRequireVerifiedCompletion(true)
	limit := 2
	a.ConfigureBudget(BudgetOverride{MaxModelRequests: &limit})
	id := createTestRun(t, a)
	if _, err := a.Run(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(id, func(s *Snapshot) error {
		s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "legacy missing translation"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resumed, err := New(store, p, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := resumed.Run(context.Background(), id)
	if err != nil || s.Run.Status != StatusCompleted || !s.Run.RequireVerifiedCompletion || len(s.Requests) != 1 || len(p.requests) != 1 || s.Result.Status != "incomplete" {
		t.Fatalf("completed resume reopened acceptance work: %+v %+v %v", s.Run, s.Result, err)
	}
}

func TestAutonomousCompletionFailedAttemptStopsWithFailedResult(t *testing.T) {
	p := &scriptedProvider{responses: []ModelResponse{{Content: `{"trace_result":{"status":"failed","summary":"attempt made no progress"}}`}}}
	a, _ := newTestAgent(t, p)
	a.SetRequireVerifiedCompletion(true)
	s, err := a.Run(context.Background(), createTestRun(t, a))
	if err != nil || s.Run.Status != StatusCompleted || s.Result.Status != "failed" || len(s.Requests) != 1 {
		t.Fatalf("failed business result forced another model turn: %+v %+v %v", s.Run, s.Result, err)
	}
}

func TestAutonomousWorkerInheritsPolicyAndCompletesDependency(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	a.SetRequireVerifiedCompletion(true)
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "one", Goal: "first"}, {ID: "two", Goal: "dependent", Dependencies: []string{"one"}}}); err != nil {
		t.Fatal(err)
	}
	// Persisted policy remains diagnostic; it does not reopen a finished visit.
	a.SetRequireVerifiedCompletion(false)
	w, err := a.DispatchTask(context.Background(), id, "one")
	if err != nil {
		t.Fatal(err)
	}
	s, err := waitAllTestWorkers(a, context.Background(), id, 5)
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil || !child.Run.RequireVerifiedCompletion || child.Run.Status != StatusCompleted || child.Result.Status != "incomplete" || s.Plan.Tasks[0].Status != "completed" || !hasString(s.Plan.Frontier, "two") || len(child.Requests) != 1 {
		t.Fatalf("business validation blocked a settled dependency: child=%+v result=%+v plan=%+v err=%v", child.Run, child.Result, s.Plan, err)
	}
}
