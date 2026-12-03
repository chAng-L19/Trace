package agent

import (
	"context"
	"testing"
)

func TestReportWaitRetirementKeepsMissingDocumentsWithoutModelRound(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, status := range []Status{StatusPaused, StatusRunning} {
			t.Run(backend+"/"+string(status), func(t *testing.T) {
				calls := 0
				provider := settlementProviderFunc(func(context.Context, ModelRequest) (ModelResponse, error) {
					calls++
					t.Fatal("old report wait requested a model round")
					return ModelResponse{}, nil
				})
				a, store := responsibilityAgent(t, backend, provider)
				id := createTestRun(t, a)
				before, err := store.Update(id, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = status, ""
					if status == StatusPaused {
						s.Run.PauseReason = "report_delivery_no_progress"
					}
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "English report is missing", Remaining: map[string]int{"en": 1}}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				cancelled, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := a.Run(cancelled, id); err == nil {
					t.Fatal("cancelled report resume was admitted")
				}
				unchanged, err := store.Load(id)
				if err != nil || valueHash(unchanged.Run) != valueHash(before.Run) || !reportDeliveryPending(&unchanged) || calls != 0 {
					t.Fatalf("cancelled report retirement wrote state: %+v %v", unchanged.Run, err)
				}
				after, err := a.Run(context.Background(), id)
				if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || reportDeliveryPending(&after) || calls != 0 || after.ReportDelivery.Error != before.ReportDelivery.Error || after.ReportDelivery.Remaining["en"] != 1 {
					t.Fatalf("report diagnostics became a scheduling gate or false delivery: run=%+v delivery=%+v calls=%d err=%v", after.Run, after.ReportDelivery, calls, err)
				}
				reloaded, err := store.Load(id)
				if err != nil || reportDeliveryPending(&reloaded) || reloaded.Run.Status != StatusCompleted || reloaded.ReportDelivery.Remaining["en"] != 1 {
					t.Fatalf("report wait returned after reload: %+v %v", reloaded.Run, err)
				}
			})
		}
	}
}

func TestReportWaitRetirementPreservesUnresolvedToolBoundary(t *testing.T) {
	s := Snapshot{Run: Run{Status: StatusPaused, PauseReason: "report_delivery_error"}, ReportDelivery: &ReportDeliveryState{Pending: true, Error: "translation missing"}}
	call := ToolCall{ID: "pending", Name: "write", Arguments: `{"path":"existing","content":"replacement"}`}
	s.Messages = []Message{{Role: "assistant", ToolCalls: []ToolCall{call}}}
	if !retireAutomaticReportWait(&s) || s.Run.Status != StatusPaused || s.Run.PauseReason != "" || reportDeliveryPending(&s) || len(pendingToolCalls(&s)) != 1 {
		t.Fatalf("report retirement crossed the unresolved tool boundary: %+v", s.Run)
	}
}
