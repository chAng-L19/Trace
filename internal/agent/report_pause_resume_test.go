package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestOperatorPauseReopensReportHistoryAsOrdinaryRun(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"steer", "follow_up"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				a, err := New(store, MockProvider{}, "")
				if err != nil {
					t.Fatal(err)
				}
				created, err := a.Create("Retain the original observation")
				if err != nil {
					t.Fatal(err)
				}
				id := created.Run.ID
				before := rootReportClaim(t, a, id, false)
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "English report is missing", Remaining: map[string]int{"en": 1}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := a.QueueMessage(id, kind, "QUEUED ROOT WORK"); err != nil {
					t.Fatal(err)
				}
				paused, err := a.Pause(id)
				if err != nil || paused.Run.PauseReason != "operator_pause" || paused.Result.Status != "success" || workerBusinessSourceHash(&paused) != workerBusinessSourceHash(&before) {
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
				resumed, err := New(reopened, settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					if calls != 1 || reportResumeOnly(ctx) || request.Purpose == "report_delivery" || len(request.Tools) == 0 {
						t.Fatal("operator resume inherited report-only scheduling")
					}
					seen := false
					for _, message := range request.Messages {
						seen = seen || message.Role == "user" && strings.Contains(message.Content, "QUEUED ROOT WORK")
					}
					if !seen {
						t.Fatal("queued work missing after reopen")
					}
					raw, err := json.Marshal(map[string]Result{"trace_result": {Status: "success", Summary: "Queued request processed from retained observations", EvidenceIDs: []string{"root-proof"}}})
					return ModelResponse{Content: string(raw)}, err
				}), "")
				if err != nil {
					t.Fatal(err)
				}
				after, err := resumed.Run(context.Background(), id)
				if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || reportDeliveryPending(&after) || after.Result.Status != "success" || after.Result.CleanupStatus != "unknown" || calls != 1 || after.HasPendingInput() || valueHash(after.Actions) != valueHash(before.Actions) || valueHash(after.Evidence) != valueHash(before.Evidence) {
					t.Fatalf("ordinary resume lost input or replayed business: run=%+v result=%+v calls=%d err=%v", after.Run, after.Result, calls, err)
				}
				if after.ReportDelivery == nil || after.ReportDelivery.Error != "English report is missing" || after.ReportDelivery.Remaining["en"] != 1 || reopened.ReportFilesComplete(&after) {
					t.Fatal("ordinary completion fabricated report delivery or erased diagnostics")
				}
				messages := 0
				for _, message := range after.Messages {
					if message.Role == "user" && message.Content == "QUEUED ROOT WORK" {
						messages++
					}
				}
				if messages != 1 {
					t.Fatalf("queued work appended %d times", messages)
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
