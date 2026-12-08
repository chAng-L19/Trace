package agent

import (
	"context"
	"strings"
	"testing"
)

func TestRuntimeAuditProviderRecoveryKeepsReportVisit(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"overflow", "length"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				a, _, id, w, calls := reportWorkerFixtureInStore(t, store, nil, false)
				before, err := store.Load(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				beforeCalls := calls.Load()
				ctx := context.Background()
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Run.Context = DefaultContextConfig()
					s.Messages = append(s.Messages, Message{Role: "user", Content: s.Run.Goal}, Message{Role: "assistant", Content: strings.Repeat("historical observation ", 200)}, Message{Role: "user", Content: "Keep the active report visit."})
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				failed, err := a.preparePiRequest(ctx, id)
				if err != nil || failed.Purpose != "" {
					t.Fatalf("expected normal parent request: purpose=%q err=%v", failed.Purpose, err)
				}
				var response ModelResponse
				var failure error = &ProviderHTTPError{StatusCode: 400, Body: "context_length_exceeded"}
				if kind == "length" {
					response = ModelResponse{StopReason: "length", Usage: &TokenUsage{OutputTokens: int64Pointer(1)}, ToolCalls: []ToolCall{{ID: "truncated", Name: "write", Arguments: "{"}}}
					failure = nil
				}
				retries := 0
				s, _, err := a.settlePiResponse(ctx, id, failed, response, failure, &retries)
				if err != nil {
					t.Fatal(err)
				}
				view, err := store.Observe(id)
				if err != nil || view.Run.Status != StatusRunning || len(s.Responses) != 1 || s.Responses[0].RequestID != failed.ID || s.Responses[0].Error == "" || len(s.Compactions) != 1 || s.Compactions[0].Status != "pending" || len(s.Requests) != 2 || len(s.Actions)+len(pendingToolCalls(&s)) != 0 {
					t.Fatalf("failed response/summary admission not atomic: run=%s responses=%d compactions=%d requests=%d err=%v", view.Run.Status, len(s.Responses), len(s.Compactions), len(s.Requests), err)
				}
				root := *a
				root.provider = &modelRetryProvider{responses: []ModelResponse{{Content: "Preserved the original observation."}}}
				s, retry, err := root.recoverProviderContext(ctx, id, failed, response, failure)
				if err != nil || !retry || len(s.Compactions) != 1 || s.Compactions[0].Status != "completed" || len(s.Actions)+len(pendingToolCalls(&s)) != 0 {
					t.Fatalf("parent recovery did not finish without replay: retry=%v err=%v", retry, err)
				}
				child, err := store.Load(w.RunID)
				if err != nil || w.Visit != 1 || w.CleanupStatus != "completed" || child.Result.Status != "success" || len(child.Actions) != 1 || child.Actions[0].CallID != "read-proof" || valueHash(child.Actions) != valueHash(before.Actions) || valueHash(child.WorkerSettlement) != valueHash(before.WorkerSettlement) || calls.Load() != beforeCalls || a.HasActiveWorkers() {
					t.Fatalf("report lost or restarted its original visit: worker=%+v actions=%d err=%v", w, len(child.Actions), err)
				}
				parent, err := store.Load(id)
				if err != nil || len(parent.Workers) != 1 || parent.Workers[0].ID != w.ID || parent.Workers[0].Visit != w.Visit || parent.Workers[0].CleanupStatus != w.CleanupStatus {
					t.Fatalf("parent recovery changed the settled worker visit or cleanup: %+v %v", parent.Workers, err)
				}
			})
		}
	}
}
