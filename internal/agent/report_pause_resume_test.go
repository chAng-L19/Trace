package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOperatorPausePreservesChildReportResumeAcrossReopen(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"steer", "follow_up"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				a, store, id, _, child := completedReportChild(t, backend)
				missing := child.Reports[len(child.Reports)-1].Files[1]
				if err := os.Remove(filepath.Join(store.root, "artifacts", missing.Hash)); err != nil {
					t.Fatal(err)
				}
				before := rootReportClaim(t, a, id, true)
				if before.Run.PauseReason != "child_report_delivery_pending" || reportDeliveryPending(&before) || before.Result.Status != "success" {
					t.Fatalf("fixture lost child-only wait: %+v", before.Run)
				}
				source := workerBusinessSourceHash(&before)
				if _, err := a.QueueMessage(id, kind, "QUEUED ROOT WORK"); err != nil {
					t.Fatal(err)
				}
				paused, err := a.Pause(id)
				if err != nil || paused.Run.PauseReason != "operator_pause" || paused.Result.Status != "success" || workerBusinessSourceHash(&paused) != source {
					t.Fatalf("operator takeover lost business: %+v %+v %v", paused.Run, paused.Result, err)
				}
				if reportPause(paused.Run) || a.checkReportParent(&paused) == nil {
					t.Fatal("saved report phase bypassed operator control")
				}
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { reopened.Close() })
				calls := 0
				resumed, err := New(reopened, settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					t.Fatalf("child-only resume sent model request: %s", request.Purpose)
					return ModelResponse{}, nil
				}), "")
				if err != nil {
					t.Fatal(err)
				}
				loaded, err := reopened.Load(id)
				if err != nil || !childReportResumePending(&loaded) || loaded.Result.Status != "success" {
					t.Fatalf("reopen lost report phase: %+v %v", loaded.Run, err)
				}
				waiting, err := resumed.Run(context.Background(), id)
				if err != nil || waiting.Run.PauseReason != "child_report_delivery_pending" || waiting.Result.Status != "success" || workerBusinessSourceHash(&waiting) != source || calls != 0 || !waiting.HasPendingInput() {
					t.Fatalf("report resume opened business: %+v %+v calls=%d %v", waiting.Run, waiting.Result, calls, err)
				}
				if ok, err := reopened.RepairReportFiles(child.Run.ID); err != nil || !ok {
					t.Fatalf("repair pinned child files: %v", err)
				}
				completed, err := resumed.Run(context.Background(), id)
				if err != nil || completed.Run.Status != StatusCompleted || calls != 0 || !completed.HasPendingInput() || workerBusinessSourceHash(&completed) != source {
					t.Fatalf("delivery completion consumed queued work: %+v calls=%d %v", completed.Run, calls, err)
				}
			})
		}
	}
}

func TestOperatorChildReportPhaseDoesNotSurviveAnotherLifecycle(t *testing.T) {
	for _, later := range []string{"run_paused", "run_started", "run_cancelled", "run_failed", "run_completed"} {
		t.Run(later, func(t *testing.T) {
			s := Snapshot{Run: Run{Status: StatusPaused, PauseReason: "operator_pause"}}
			addEvent(&s, "run_paused", "take over report wait", map[string]any{"report_pause_reason": "child_report_delivery_pending"})
			if !childReportResumePending(&s) {
				t.Fatal("current saved phase missing")
			}
			addEvent(&s, later, "later lifecycle", nil)
			if childReportResumePending(&s) {
				t.Fatal("stale report phase reused")
			}
		})
	}
}
