package agent

import (
	"context"
	"testing"
	"time"

	"trace/internal/mcp"
)

func TestWorkerReportSkipsMCPCloneAndPreservesCleanupReceipt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Plan.Capacity = 1
				s.Plan.Tasks[0].ResourceKeys = []string{"fixture-reader"}
				s.Plan.Tasks[1].ResourceKeys = []string{"fixture-reader"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
				t.Fatal(err)
			}
			before, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			// Any attempt to reconnect the registry would fail before translation.
			a.registry.SetMCPConfig("bad-report-clone", mcp.Config{Name: "bad-report-clone", URL: "://invalid"})
			if _, err := a.ResumeWorker(context.Background(), id, w.ID); err != nil {
				t.Fatal(err)
			}
			parent, err := waitAllTestWorkers(a, context.Background(), id, 10)
			child, loadErr := store.Load(w.RunID)
			if err != nil || loadErr != nil || calls.Load() != 4 || len(child.Actions) != 1 || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || parent.Workers[0].Status != "completed" || parent.Workers[0].Visit != w.Visit || parent.Workers[0].CleanupStatus != "completed" {
				t.Fatalf("report-only delivery reopened tools or revoked the dependent claim: %+v %+v err=%v/%v", parent.Plan, parent.Workers, err, loadErr)
			}
			if valueHash(before.WorkerSettlement) != valueHash(child.WorkerSettlement) || reportDeliveryPending(&child) || !a.reportFilesComplete(&child) {
				t.Fatalf("report delivery changed the fixed cleanup receipt or left files missing: %+v", child.WorkerSettlement)
			}
		})
	}
}

func TestWorkerNestedReportDeliveryKeepsBusinessUntilSourceRevoked(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, tc := range []struct{ reason, revoke string }{
			{"child_report_delivery_pending", "leaf_evidence"},
			{"child_report_delivery_pending", "leaf_cleanup"},
			{"report_translation_missing", "leaf_cleanup"},
		} {
			t.Run(backend+"/"+tc.reason+"/"+tc.revoke, func(t *testing.T) {
				a, store, id, middle, midCalls := reportWorkerFixture(t, backend, nil)
				_, _, otherID, leaf, leafCalls := reportWorkerFixtureInStore(t, store, nil)
				other, err := store.Load(otherID)
				if err != nil {
					t.Fatal(err)
				}
				// Reuse two independent file-read ledgers. Bind the leaf to its new
				// parent before pinning the receipt, never after the revocation below.
				grandchild, err := store.Update(leaf.RunID, func(s *Snapshot) error {
					s.Run.ParentRunID, s.WorkerContext.ParentRunID = middle.RunID, middle.RunID
					s.WorkerSettlement.ParentRunID = middle.RunID
					s.WorkerSettlement.BusinessSourceHash = workerBusinessSourceHash(s)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				child, err := store.Update(middle.RunID, func(s *Snapshot) error {
					s.Plan.Tasks = append([]PlanTask(nil), other.Plan.Tasks[:1]...)
					s.Workers = []AgentWorker{leaf}
					s.ChildReports = []ChildReport{a.storedChildReport(s.Run.ID, leaf, &grandchild, "completed")}
					if tc.reason == "child_report_delivery_pending" {
						// Actual finish order: stop for the leaf before opening our own report request.
						s.ReportDelivery = nil
						s.Run.Status, s.Run.PauseReason = StatusCompleted, ""
						_, err := a.deferForChildReportDelivery(s)
						return err
					}
					return nil // Historical case: both the middle and the leaf owe reports.
				})
				if err != nil || child.Run.PauseReason != tc.reason || child.Result.Status != "success" || !child.delegatedDescendantsRetired {
					t.Fatalf("invalid three-level fixture: %+v %+v %v", child.Run, child.Result, err)
				}
				before := valueHash(child.WorkerSettlement)
				unlock, err := store.AcquireRunLock(middle.RunID)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				parent, err := store.Update(id, func(s *Snapshot) error {
					// The child receipt is durable; its parent projection has not committed yet.
					s.Plan.Tasks[0].Status = "running"
					s.Workers[0].Status, s.Workers[0].CleanupStatus = "running", "pending"
					s.Workers[0].SettledVisit = nil
					return a.applyWorkerSettlementLocked(s, middle)
				})
				if err != nil || !taskDone(parent.Plan.Tasks[0]) || !hasString(parent.Plan.Frontier, "next") || parent.Workers[0].Status != "paused" || parent.Workers[0].CleanupStatus != "completed" || parent.Workers[0].Visit != middle.Visit {
					t.Fatalf("report debt revoked settled business: %+v %+v %v", parent.Plan, parent.Workers, err)
				}
				if len(parent.ChildReports) == 0 || !parent.ChildReports[len(parent.ChildReports)-1].DeliveryPending {
					t.Fatal("parent published full delivery before the leaf supplied its file")
				}
				if _, release, _, err := a.prepareWorkerResume(context.Background(), child); err == nil {
					release()
					t.Fatal("middle report passed its descendant delivery gate")
				}
				if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
					t.Fatalf("verified dependency could not be consumed before leaf repair: %v", err)
				}
				if _, err := store.Update(leaf.RunID, func(s *Snapshot) error {
					if tc.revoke == "leaf_cleanup" {
						s.WorkerSettlement.CleanupStatus = "unknown"
					} else {
						s.Evidence[0].Content += " changed"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				parent, err = store.Load(id)
				if err != nil || taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "uncertain" || hasString(parent.Plan.Frontier, "next") {
					t.Fatalf("root retained a revoked nested dependency: %+v %v", parent.Plan, err)
				}
				child, err = store.Load(middle.RunID)
				if err != nil || valueHash(child.WorkerSettlement) != before || midCalls.Load() != 3 || leafCalls.Load() != 3 {
					t.Fatalf("report wait rewrote the original receipt or replayed work: %v", err)
				}
			})
		}
	}
}

func TestRootReportResumeDoesNotWakePausedBusinessWorker(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
		s.Run.Status, s.Run.PauseReason = StatusPaused, "parent_pause"
	}); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(w.RunID)
	if err != nil || before.Run.PauseReason != "parent_pause" || before.WorkerSettlement == nil {
		t.Fatalf("missing auto-resumable business worker: %+v %v", before.Run, err)
	}
	ctx := context.WithValue(context.Background(), reportResumeKey{}, "root-report-source")
	if err := a.resumePausedWorkers(ctx, id); err != nil {
		t.Fatal(err)
	}
	parent, err := store.Load(id)
	if err != nil || parent.Workers[0].Visit != w.Visit || parent.Workers[0].Status != "paused" || !parent.Plan.Tasks[0].LeaseUntil.IsZero() || a.HasActiveWorkers() {
		t.Fatalf("root report woke a business worker: %+v %v", parent.Workers, err)
	}
}

func TestWorkerEarlyReportFindingSourceBinding(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			_, store, id, w, _ := reportWorkerFixture(t, backend, nil)
			child, err := store.Update(w.RunID, func(s *Snapshot) error {
				s.Findings = append(s.Findings, Finding{ID: "finding", Title: "Source-bound finding", RootCause: "Observed marker", EvidenceIDs: append([]string(nil), s.Result.EvidenceIDs...)})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := store.ChildReports(id)
			if err != nil || rows[0].SourceStatus != "changed" {
				t.Fatalf("finding business change retained old source: %+v %v", rows, err)
			}
			early := newChildReport(id, w, &child, "pending")
			if _, err := store.Update(id, func(s *Snapshot) error { appendChildReport(s, early); return nil }); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(w.RunID, func(s *Snapshot) error {
				body := u7Text
				s.Findings[0].Report, s.Findings[0].UpdatedAt = &body, time.Now().UTC()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			rows, err = store.ChildReports(id)
			if err != nil || rows[len(rows)-1].SourceStatus != "available" {
				t.Fatalf("translation changed finding business source: %+v %v", rows, err)
			}
			if _, err := store.Update(w.RunID, func(s *Snapshot) error { s.Findings[0].Title += " changed"; return nil }); err != nil {
				t.Fatal(err)
			}
			rows, err = store.ChildReports(id)
			if err != nil || rows[len(rows)-1].SourceStatus != "changed" {
				t.Fatalf("changed title reused early hash: %+v %v", rows, err)
			}
		})
	}
}
