package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerReportFinishRechecksLeafFilesAfterProvider(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			a, store, rootID, middle, _ := reportWorkerFixture(t, backend, nil)
			leafAgent, _, oldParentID, leaf, _ := reportWorkerFixtureInStore(t, store, nil)
			if _, err := leafAgent.Run(ctx, leaf.RunID); err != nil {
				t.Fatal(err)
			}
			oldParent, err := store.Load(oldParentID)
			if err != nil {
				t.Fatal(err)
			}
			leaf = oldParent.Workers[0]
			grandchild, err := store.Update(leaf.RunID, func(s *Snapshot) error {
				s.Run.ParentRunID, s.WorkerContext.ParentRunID = middle.RunID, middle.RunID
				s.WorkerSettlement.ParentRunID = middle.RunID
				s.WorkerSettlement.BusinessSourceHash = workerBusinessSourceHash(s)
				return nil
			})
			if err != nil || leaf.Status != "completed" || !store.ReportFilesComplete(&grandchild) {
				t.Fatalf("leaf is not fully delivered: %+v %v", leaf, err)
			}
			before, err := store.Update(middle.RunID, func(s *Snapshot) error {
				s.Plan.Tasks = append([]PlanTask(nil), oldParent.Plan.Tasks[:1]...)
				s.Workers = []AgentWorker{leaf}
				s.ChildReports = []ChildReport{a.storedChildReport(s.Run.ID, leaf, &grandchild, "completed")}
				return nil
			})
			if err != nil || !reportBusinessSettled(rootID, middle, &before) || !reportDeliveryPending(&before) {
				t.Fatalf("middle is not eligible for report-only resume: %v", err)
			}
			root, err := store.Load(rootID)
			if err != nil {
				t.Fatal(err)
			}
			rootReceipts := valueHash(root.ChildReports)
			report := preferredReport(grandchild)
			if report == nil || report.Kind != "final" || len(report.Files) != 2 {
				t.Fatal("leaf did not archive a fixed bilingual final report")
			}
			english := filepath.Join(store.root, "artifacts", report.Files[1].Hash)
			calls := 0
			a.provider = settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
				calls++
				if calls != 1 || r.Purpose != "report_delivery" || len(r.Tools) != 0 {
					return ModelResponse{}, fmt.Errorf("unexpected model call %d during report repair: %q", calls, r.Purpose)
				}
				if err := os.Remove(english); err != nil {
					return ModelResponse{}, err
				}
				return u7TranslationResponse(r)
			})
			waiting, err := a.Run(ctx, middle.RunID)
			if err != nil || calls != 1 || !waitingForChildReports(waiting.Run) || reportDeliveryPending(&waiting) || workerBusinessSourceHash(&waiting) != workerBusinessSourceHash(&before) || valueHash(waiting.WorkerSettlement) != valueHash(before.WorkerSettlement) {
				t.Fatalf("mid-request leaf loss didn't preserve the middle result: %+v calls=%d err=%v", waiting.Run, calls, err)
			}
			root, err = store.Load(rootID)
			if err != nil || valueHash(root.ChildReports) != rootReceipts || root.Workers[0].Status != "paused" || root.Workers[0].Visit != middle.Visit || root.Plan.Tasks[0].Status != "verified" || !hasString(root.Plan.Frontier, "next") {
				t.Fatalf("root prematurely published full delivery or lost the dependency: %+v %v", root.Plan, err)
			}
			if _, err := os.Stat(english); !os.IsNotExist(err) {
				t.Fatalf("expected missing leaf file before explicit repair: %v", err)
			}
			if ok, err := store.RepairReportFiles(leaf.RunID); !ok || err != nil {
				t.Fatalf("leaf CAS repair: %t %v", ok, err)
			}
			final, err := a.Run(ctx, middle.RunID)
			if err != nil || final.Run.Status != StatusCompleted || calls != 1 || !store.ReportFilesComplete(&final) || workerBusinessSourceHash(&final) != workerBusinessSourceHash(&before) || valueHash(final.WorkerSettlement) != valueHash(before.WorkerSettlement) {
				t.Fatalf("explicit resume did not finish from pinned files alone: %+v calls=%d err=%v", final.Run, calls, err)
			}
			root, err = store.Load(rootID)
			if err != nil || root.Workers[0].Status != "completed" || root.Workers[0].Visit != middle.Visit || len(root.ChildReports) == 0 || root.ChildReports[len(root.ChildReports)-1].DeliveryPending {
				t.Fatalf("root did not receive repaired delivery on the original visit: %+v %v", root.Workers, err)
			}
		})
	}
}
