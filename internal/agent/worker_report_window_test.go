package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerReportFinishIgnoresLeafCASLoss(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			a, store, rootID, middle, midCalls := reportWorkerFixture(t, backend, nil)
			_, _, oldParentID, leaf, leafCalls := reportWorkerFixtureInStore(t, store, nil)
			oldParent, err := store.Load(oldParentID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(leaf.RunID, func(s *Snapshot) error {
				s.Run.ParentRunID, s.WorkerContext.ParentRunID = middle.RunID, middle.RunID
				s.WorkerSettlement.ParentRunID = middle.RunID
				s.WorkerSettlement.BusinessSourceHash = workerBusinessSourceHash(s)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			grandchild := storeWorkerFinalReport(t, store, leaf.RunID)
			before, err := store.Update(middle.RunID, func(s *Snapshot) error {
				s.Plan.Tasks = append([]PlanTask(nil), oldParent.Plan.Tasks[:1]...)
				s.Workers = []AgentWorker{leaf}
				s.ChildReports = []ChildReport{a.storedChildReport(s.Run.ID, leaf, &grandchild, "completed")}
				return nil
			})
			if err != nil || !before.delegatedDescendantsRetired {
				t.Fatalf("invalid nested source: %v", err)
			}
			report := preferredReport(grandchild)
			if report == nil || report.Kind != "final" || len(report.Files) != 2 {
				t.Fatal("missing leaf bilingual CAS")
			}
			english := filepath.Join(store.root, "artifacts", report.Files[1].Hash)
			source, _, _ := finalReportTurn(&before)
			calls := 0
			a.provider = settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
				calls++
				if calls != 1 || r.Purpose == "report_delivery" || len(r.Tools) == 0 {
					return ModelResponse{}, fmt.Errorf("unexpected report-only call %d: %q", calls, r.Purpose)
				}
				if err := os.Remove(english); err != nil {
					return ModelResponse{}, err
				}
				return ModelResponse{Content: source}, nil
			})
			if _, err := a.QueueMessage(middle.RunID, "follow_up", "Use the existing business result."); err != nil {
				t.Fatal(err)
			}
			final, err := a.Run(ctx, middle.RunID)
			if err != nil || calls != 1 || final.Run.Status != StatusCompleted || final.Run.PauseReason != "" || reportDeliveryPending(&final) || len(final.Actions) != 1 || valueHash(final.Actions) != valueHash(before.Actions) {
				t.Fatalf("leaf CAS loss forced another turn: %+v calls=%d err=%v", final.Run, calls, err)
			}
			root, err := store.Load(rootID)
			if err != nil || root.Workers[0].Status != "completed" || root.Workers[0].Visit != middle.Visit+1 || root.Workers[0].CleanupStatus != "completed" || !taskDone(root.Plan.Tasks[0]) {
				t.Fatalf("report CAS loss revoked lifecycle completion: %+v %+v %v", root.Plan, root.Workers, err)
			}
			leafAfter, err := store.Load(leaf.RunID)
			if err != nil || store.ReportFilesComplete(&leafAfter) || valueHash(leafAfter.WorkerSettlement) != valueHash(grandchild.WorkerSettlement) {
				t.Fatalf("missing leaf bytes were hidden or cleanup changed: %v", err)
			}
			if _, err := os.Stat(english); !os.IsNotExist(err) {
				t.Fatalf("expected missing CAS: %v", err)
			}
			if ok, err := store.RepairReportFiles(leaf.RunID); !ok || err != nil {
				t.Fatalf("explicit leaf CAS repair: %t %v", ok, err)
			}
			again, err := a.Run(ctx, middle.RunID)
			leafAfter, loadErr := store.Load(leaf.RunID)
			if err != nil || loadErr != nil || calls != 1 || midCalls.Load() != 2 || leafCalls.Load() != 2 || again.Run.Status != StatusCompleted || valueHash(again.WorkerSettlement) != valueHash(final.WorkerSettlement) || !store.ReportFilesComplete(&leafAfter) || valueHash(leafAfter.Reports) != valueHash(grandchild.Reports) || valueHash(leafAfter.Actions) != valueHash(grandchild.Actions) {
				t.Fatalf("storage repair reopened execution: %+v err=%v/%v", again.Run, err, loadErr)
			}
		})
	}
}
