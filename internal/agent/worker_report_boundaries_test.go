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
			if err != nil || loadErr != nil || calls.Load() != 2 || len(child.Actions) != 1 || parent.Plan.Tasks[0].Status != "verified" || parent.Plan.Tasks[1].Status != "running" || parent.Workers[0].Status != "completed" || parent.Workers[0].Visit != w.Visit || parent.Workers[0].CleanupStatus != "completed" {
				t.Fatalf("completed report debt reopened tools or revoked the dependent claim: %+v %+v err=%v/%v", parent.Plan, parent.Workers, err, loadErr)
			}
			if valueHash(before.WorkerSettlement) != valueHash(child.WorkerSettlement) || reportDeliveryPending(&child) || a.reportFilesComplete(&child) {
				t.Fatalf("report diagnostics changed the fixed cleanup receipt or fabricated files: %+v", child.WorkerSettlement)
			}
		})
	}
}

func TestWorkerNestedReportDeliveryKeepsBusinessUntilSourceRevoked(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, revoke := range []string{"leaf_evidence", "leaf_cleanup"} {
			t.Run(backend+"/"+revoke, func(t *testing.T) {
				a, store, id, middle, midCalls := reportWorkerFixture(t, backend, nil)
				_, _, otherID, leaf, leafCalls := reportWorkerFixtureInStore(t, store, nil)
				other, err := store.Load(otherID)
				if err != nil {
					t.Fatal(err)
				}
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
					return nil
				})
				if err != nil || child.Run.Status != StatusCompleted || child.Result.Status != "success" || !child.delegatedDescendantsRetired {
					t.Fatalf("invalid nested completed fixture: %+v %+v %v", child.Run, child.Result, err)
				}
				before := valueHash(child.WorkerSettlement)
				unlock, err := store.AcquireRunLock(middle.RunID)
				if err != nil {
					t.Fatal(err)
				}
				parent, settleErr := store.Update(id, func(s *Snapshot) error {
					s.Plan.Tasks[0].Status = "running"
					s.Workers[0].Status, s.Workers[0].CleanupStatus = "running", "pending"
					s.Workers[0].SettledVisit = nil
					return a.applyWorkerSettlementLocked(s, middle)
				})
				ctx, release, resumed, resumeErr := a.prepareWorkerResume(context.Background(), child)
				if release != nil {
					release()
				}
				unlock()
				if settleErr != nil || resumeErr != nil || release != nil || workerReportOnly(ctx) || resumed.Visit != middle.Visit || !taskDone(parent.Plan.Tasks[0]) || parent.Workers[0].Status != "completed" || parent.Workers[0].CleanupStatus != "completed" || !hasString(parent.Plan.Frontier, "next") {
					t.Fatalf("nested missing files gated completion: %+v %+v err=%v/%v", parent.Plan, parent.Workers, settleErr, resumeErr)
				}
				if len(parent.ChildReports) == 0 || !parent.ChildReports[len(parent.ChildReports)-1].DeliveryPending {
					t.Fatal("missing nested report diagnostic lost")
				}
				if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Update(leaf.RunID, func(s *Snapshot) error {
					if revoke == "leaf_cleanup" {
						s.WorkerSettlement.CleanupStatus, s.WorkerSettlement.CleanupVersion = "unknown", 0
					} else {
						s.Evidence[0].Content += " changed"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				child, err = store.Load(middle.RunID)
				if err != nil || valueHash(child.WorkerSettlement) != before || child.Run.Status != StatusCompleted || midCalls.Load() != 2 || leafCalls.Load() != 2 {
					t.Fatalf("nested diagnostics replayed or rewrote receipt: %v", err)
				}
				if revoke == "leaf_evidence" {
					if child.Plan.Tasks[0].Status == "verified" || !taskDone(child.Plan.Tasks[0]) {
						t.Fatal("revoked proof remained verified or revived execution")
					}
				} else {
					if child.delegatedDescendantsRetired {
						t.Fatal("unknown leaf cleanup was treated as retired")
					}
					current, err := store.Load(leaf.RunID)
					if err != nil || workerReportCleanupSettled(middle.RunID, leaf, &current) {
						t.Fatalf("unknown current cleanup used the original receipt: %v", err)
					}
				}
				parent, err = store.Load(id)
				if err != nil || !taskDone(parent.Plan.Tasks[0]) || parent.Plan.Tasks[1].Status != "running" {
					t.Fatalf("nested diagnostic revived root execution: %+v %v", parent.Plan, err)
				}
			})
		}
	}
}

func TestRootReportResumeDoesNotWakePausedBusinessWorker(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, id, w, func(s *Snapshot) { s.Run.Status, s.Run.PauseReason = StatusPaused, "parent_pause" }); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(w.RunID)
	if err != nil || before.Run.PauseReason != "parent_pause" || before.WorkerSettlement == nil {
		t.Fatalf("missing business pause: %+v %v", before.Run, err)
	}
	if _, err := store.Update(id, func(s *Snapshot) error {
		s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
		s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "missing report documents"}
		retireAutomaticReportWait(s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	parent, err := store.Load(id)
	after, loadErr := store.Load(w.RunID)
	if err != nil || loadErr != nil || reportDeliveryPending(&parent) || reportPause(parent.Run) || parent.ReportDelivery.Error != "missing report documents" || parent.Workers[0].Visit != w.Visit || parent.Workers[0].Status != "paused" || !parent.Plan.Tasks[0].LeaseUntil.IsZero() || a.HasActiveWorkers() || valueHash(before.WorkerSettlement) != valueHash(after.WorkerSettlement) || after.Run.PauseReason != "parent_pause" {
		t.Fatalf("retiring report wait woke business execution: %+v err=%v/%v", parent.Workers, err, loadErr)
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
