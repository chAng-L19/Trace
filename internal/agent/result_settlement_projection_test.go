package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSettledWorkerCleanupProjectsWithoutInventingBusinessSuccess(t *testing.T) {
	a, store, parent, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, parent, w, func(s *Snapshot) {
		resultValidationSource(t, s, "observed", "submit", "builtin", `{"correct":true,"awarded":100}`)
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "Submitted; original observation is observed."})
		s.Run.Status = StatusCompleted
	}); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Result.Status != "incomplete" || child.Result.CleanupStatus != "unknown" {
		t.Fatalf("cleanup/business conflated: %+v", child.Result)
	}
	originalActions, originalRequests := valueHash(child.Actions), valueHash(child.Requests)
	stored, err := store.Observe(parent)
	if err != nil {
		t.Fatal(err)
	}
	row, err := a.readWorkerObservation(context.Background(), parent, stored.Workers[0], nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if row.BusinessStatus != "incomplete" || row.CleanupStatus != "completed" || row.LatestEvidence == nil {
		t.Fatalf("handoff lost saved status/evidence: %+v", row)
	}
	projection, err := a.modelWorkerObservationContext(context.Background(), parent, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	previews, _, _ := strings.Cut(projection, workerObservationBatchHeader)
	if !strings.Contains(previews, w.RunID) {
		t.Fatal("settled source absent from coordinator context")
	}
	again, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if originalActions != valueHash(again.Actions) || originalRequests != valueHash(again.Requests) {
		t.Fatal("observation replayed or rewrote execution")
	}
}

func TestCleanupProjectionRejectsUnboundSettlement(t *testing.T) {
	s := Snapshot{Run: Run{ID: "child", ParentRunID: "parent", ParentTaskID: "task", Status: StatusCompleted}, WorkerSettlement: &WorkerSettlement{RunID: "other", ParentRunID: "parent", TaskID: "task", CleanupStatus: "completed", ObservedAt: time.Now()}}
	refreshResult(&s)
	if s.Result.CleanupStatus != "unknown" {
		t.Fatal("foreign receipt promoted cleanup")
	}
}

func TestWorkerSettlementPreservesBusinessSourceHash(t *testing.T) {
	a, store, parent, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, parent, w, func(s *Snapshot) {
		resultValidationSource(t, s, "proof", "read", "builtin", "fixture-ready")
		resultValidationClaim(t, s, Result{Status: "success", EvidenceIDs: []string{"proof"}, Answers: []Answer{{Value: "fixture-ready", EvidenceIDs: []string{"proof"}}}})
	}); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !child.WorkerSettlement.matches(parent, w) || child.WorkerSettlement.CleanupStatus != "completed" {
		t.Fatal("missing completed receipt for the business visit")
	}
	if !pinnedReportBusiness(&child) || child.Result.CleanupStatus != "unknown" {
		t.Fatalf("settlement invalidated the verified business source: %+v", child.Result)
	}
}

func TestWorkerObservationCleanupRequiresCurrentVisit(t *testing.T) {
	a, store, parent, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, parent, w, func(s *Snapshot) {
		resultValidationSource(t, s, "proof", "read", "builtin", "observed-proof")
		r := VerificationRequirement{ID: "cleanup", Description: "cleanup observed", Category: "cleanup", ToolID: "read", ArgumentsHash: promptHash("{}"), Predicate: EvidencePredicate{Kind: "contains", Value: "observed-proof"}}
		s.Requirements = []VerificationRequirement{r}
		s.Checks = []VerificationCheck{{RequirementID: r.ID, RequirementHash: valueHash(r), EvidenceIDs: []string{"proof"}, References: []EvidenceReference{{ID: "proof", Hash: s.Evidence[0].ContentHash}}}}
		s.Run.Status = StatusCompleted
	}); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Result.CleanupStatus != "completed" || !child.WorkerSettlement.matches(parent, w) || child.WorkerSettlement.CleanupStatus != "completed" {
		t.Fatal("expected independent business and resource cleanup for the original visit")
	}
	w.Visit++
	row, err := a.readWorkerObservation(context.Background(), parent, w, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !row.Available || row.LatestEvidence == nil || row.CleanupStatus != "" {
		t.Fatalf("new visit must retain evidence without inheriting cleanup: %+v", row)
	}
}

func TestWorkerWaitIgnoresSettledObservationPreview(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, parent, workers := workerWaitFixture(t, backend, 2)
			settled, live := workers[0], workers[1]
			unlock, err := store.AcquireRunLock(live.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			saveWorkerWaitFacts(t, store, settled, "unread-history")
			if err := settlementOperation(t, a, store, parent, settled, func(s *Snapshot) {
				s.Run.Status = StatusCompleted
			}); err != nil {
				t.Fatal(err)
			}
			// The child can finish before the parent settles the still-running visit.
			if _, err := store.Update(live.RunID, func(s *Snapshot) error {
				s.Run.Status = StatusCompleted
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			request, err := a.preparePiRequest(ctx, parent)
			if err != nil {
				t.Fatal(err)
			}
			batches := workerWaitBatches(t, parent, request)
			if len(batches) != 1 || batches[0].WorkerID != settled.ID || len(batches[0].Evidence) != 1 {
				t.Fatalf("missing unread settled history: %+v", batches)
			}
			ctx = workerObservationContext(ctx, parent, request)
			baseline, ok := ctx.Value(workerObservationBaselineKey{}).(workerObservationBaseline)
			rows, err := a.runningWorkerObservations(ctx, parent)
			if err != nil || len(rows) != 1 || rows[0].WorkerID != live.ID || rows[0].SourceStatus != string(StatusCompleted) {
				t.Fatalf("expected one running parent entry with a completed child: %+v %v", rows, err)
			}
			if !ok || len(baseline.observations) != 1 || len(baseline.wakeups) != 1 ||
				baseline.observations[live.ID] != workerObservationFingerprint(rows[0]) || baseline.wakeups[live.ID] != workerObservationWakeFingerprint(rows[0]) {
				t.Fatalf("wait baseline must contain only the parent-listed running visit: %+v", baseline)
			}
			var reason string
			if _, err := a.waitWorkers(ctx, parent, 1, &reason); err != nil || reason != "timeout" {
				t.Fatalf("unchanged first wait woke on settled history: reason=%q err=%v", reason, err)
			}
		})
	}
}
