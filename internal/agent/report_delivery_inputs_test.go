package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReportWaitRetirementDeliversBusinessInputsOnce(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, input := range []string{"follow_up", "worker_local", "worker_child"} {
			t.Run(backend+"/"+input, func(t *testing.T) {
				dir := t.TempDir()
				original, next := filepath.Join(dir, "original.txt"), filepath.Join(dir, "next.txt")
				for path, text := range map[string]string{original: "original-marker", next: "next-marker"} {
					if err := os.WriteFile(path, []byte(text), 0600); err != nil {
						t.Fatal(err)
					}
				}
				read := func(id, path string) (ModelResponse, error) {
					args, err := json.Marshal(map[string]string{"path": path})
					return ModelResponse{ToolCalls: []ToolCall{{ID: id, Name: "read", Arguments: string(args)}}}, err
				}
				var a *Agent
				var store *Store
				var receiver, sender, to string
				var worker AgentWorker
				if input == "worker_child" {
					var calls *atomic.Int32
					a, store, sender, worker, calls = reportWorkerFixture(t, backend, nil)
					if calls.Load() != 2 {
						t.Fatal("initial child completion requested translation")
					}
					receiver, to = worker.RunID, worker.ID
				} else {
					store, _ = u7Store(t, backend)
					calls := 0
					var err error
					a, err = New(store, settlementProviderFunc(func(_ context.Context, request ModelRequest) (ModelResponse, error) {
						calls++
						if calls == 1 {
							return read("original-read", original)
						}
						if calls != 2 {
							t.Fatal("initial completion requested translation")
						}
						return ModelResponse{Content: "The original observation is retained; cleanup remains unknown."}, nil
					}), "")
					if err != nil {
						t.Fatal(err)
					}
					a.SetSuccessContains("original-marker")
					created, err := a.CreateConfigured("Read the original observation", RunConfiguration{role: "worker", ReportPolicy: "all"})
					if err != nil {
						t.Fatal(err)
					}
					receiver, sender, to = created.Run.ID, created.Run.ID, "parent"
					first, err := a.Run(context.Background(), receiver)
					if err != nil || first.Run.Status != StatusCompleted || calls != 2 || reportDeliveryPending(&first) {
						t.Fatalf("initial completion forced delivery: %+v calls=%d err=%v", first.Run, calls, err)
					}
				}
				before, err := store.Update(receiver, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "report_delivery_no_progress"
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "English report is missing", Remaining: map[string]int{"en": 1}}
					return nil
				})
				if err != nil || len(before.Actions) != 1 {
					t.Fatalf("initial observation missing: %v", err)
				}
				follow := "Read the additional observation " + next
				const steer = "Keep the original observation distinct."
				if input == "follow_up" {
					if _, err := a.QueueMessage(receiver, "steer", steer); err != nil {
						t.Fatal(err)
					}
					if _, err := a.QueueMessage(receiver, "follow_up", follow); err != nil {
						t.Fatal(err)
					}
				} else if _, err := a.SendWorkerMessage(sender, "parent", to, follow); err != nil {
					t.Fatal(err)
				}
				calls := 0
				a.provider = settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					if reportResumeOnly(ctx) || request.Purpose == "report_delivery" || len(request.Tools) == 0 {
						t.Fatal("queued input entered a report-only request")
					}
					if calls == 1 {
						seenFollow, seenSteer := false, input != "follow_up"
						for _, message := range request.Messages {
							seenFollow = seenFollow || message.Role == "user" && strings.Contains(message.Content, follow)
							seenSteer = seenSteer || message.Role == "user" && message.Content == steer
						}
						if !seenFollow || !seenSteer {
							t.Fatal("ordinary recovery omitted queued input")
						}
						return read("next-read", next)
					}
					if calls != 2 {
						t.Fatal("completion forced another report round")
					}
					var result ToolResult
					if err := json.Unmarshal([]byte(lastConversationMessage(request).Content), &result); err != nil {
						return ModelResponse{}, err
					}
					evidence := append(append([]string(nil), before.Result.EvidenceIDs...), result.EvidenceID)
					raw, err := json.Marshal(map[string]Result{"trace_result": {Status: "success", Summary: "Both observations retained", EvidenceIDs: evidence}})
					return ModelResponse{Content: string(raw)}, err
				})
				if input == "worker_child" {
					if _, err := a.ResumeWorker(context.Background(), sender, worker.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := waitAllTestWorkers(a, context.Background(), sender, 10); err != nil {
						t.Fatal(err)
					}
				} else if _, err := a.Run(context.Background(), receiver); err != nil {
					t.Fatal(err)
				}
				if err := a.DeliverWorkerMessages(receiver); err != nil {
					t.Fatal(err)
				}
				after, err := store.Load(receiver)
				if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || calls != 2 || after.HasPendingInput() || reportDeliveryPending(&after) || after.Result.Status != "success" || store.ReportFilesComplete(&after) {
					t.Fatalf("ordinary input recovery failed: run=%+v result=%+v calls=%d err=%v", after.Run, after.Result, calls, err)
				}
				if len(after.Actions) != 2 || valueHash(after.Actions[0]) != valueHash(before.Actions[0]) || after.Actions[1].CallID != "next-read" || after.Actions[1].Status != "completed" || after.ReportDelivery == nil || after.ReportDelivery.Error != before.ReportDelivery.Error || after.ReportDelivery.Remaining["en"] != 1 {
					t.Fatal("recovery replayed an action or erased missing-report diagnostics")
				}
				messages := 0
				for _, message := range after.Messages {
					if message.Role == "user" && strings.Contains(message.Content, follow) {
						messages++
					}
				}
				if messages != 1 {
					t.Fatalf("queued input appended %d times", messages)
				}
				if input == "follow_up" {
					if len(after.Mailbox) != 2 || after.Mailbox[0].Pending() || after.Mailbox[1].Pending() {
						t.Fatal("mailbox input was lost or not acknowledged")
					}
				} else {
					root, err := store.Load(sender)
					if err != nil {
						t.Fatal(err)
					}
					matched := 0
					for _, message := range root.WorkerMessages {
						if message.From == "parent" && message.To == to && message.Content == follow {
							matched++
							if !message.Delivered {
								t.Fatal("worker input was not acknowledged")
							}
						}
					}
					if matched != 1 {
						t.Fatalf("worker input registered %d times", matched)
					}
				}
			})
		}
	}
}
