package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func rootReportClaim(t *testing.T, a *Agent, id string, complete bool) Snapshot {
	t.Helper()
	s, err := a.store.Update(id, func(s *Snapshot) error {
		if len(s.Plan.Tasks) > 1 {
			s.Plan.Tasks = s.Plan.Tasks[:1]
		}
		resultValidationSource(t, s, "root-proof", "read", "builtin", "root observation")
		body := u7Text
		if !complete {
			body.En = ""
		}
		resultValidationClaim(t, s, Result{Status: "success", Summary: "Root observation retained", EvidenceIDs: []string{"root-proof"}, Report: &body})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRootReportResumeDoesNotWaitForDescendantDocuments(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, w, calls := reportWorkerFixture(t, backend, nil)
			child, err := store.Load(w.RunID)
			if err != nil || child.Run.Status != StatusCompleted || store.ReportFilesComplete(&child) {
				t.Fatalf("expected completed child with missing reports: %+v %v", child.Run, err)
			}
			if err := a.DeliverWorkerMessages(id); err != nil {
				t.Fatal(err)
			}
			before := rootReportClaim(t, a, id, true)
			source, requests := workerBusinessSourceHash(&before), calls.Load()
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Run.Status, s.Run.PauseReason = StatusPaused, "child_report_delivery_pending"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			after, err := a.Run(context.Background(), id)
			if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || reportDeliveryPending(&after) || after.Result.Status != "success" || workerBusinessSourceHash(&after) != source || calls.Load() != requests || valueHash(after.Actions) != valueHash(before.Actions) {
				t.Fatalf("missing child reports reopened execution: run=%+v result=%+v err=%v", after.Run, after.Result, err)
			}
			reloaded, err := store.Load(w.RunID)
			if err != nil || store.ReportFilesComplete(&reloaded) || valueHash(child.Reports) != valueHash(reloaded.Reports) || valueHash(child.WorkerSettlement) != valueHash(reloaded.WorkerSettlement) {
				t.Fatalf("retiring the parent wait changed child delivery or cleanup: %v", err)
			}
		})
	}
}

func TestRootReportResumeProcessesQueuedInputWithTools(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, kind := range []string{"steer", "follow_up"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				path := filepath.Join(t.TempDir(), "next.txt")
				if err := os.WriteFile(path, []byte("next observation"), 0600); err != nil {
					t.Fatal(err)
				}
				calls := 0
				a, err := New(store, settlementProviderFunc(func(ctx context.Context, request ModelRequest) (ModelResponse, error) {
					calls++
					if reportResumeOnly(ctx) || request.Purpose == "report_delivery" || len(request.Tools) == 0 {
						t.Fatal("queued work inherited report-only capabilities")
					}
					if calls == 1 {
						seen := 0
						for _, message := range request.Messages {
							if message.Role == "user" && message.Content == "QUEUED ROOT WORK" {
								seen++
							}
						}
						if seen != 1 {
							t.Fatalf("queued input appeared %d times", seen)
						}
						args, err := json.Marshal(map[string]string{"path": path})
						return ModelResponse{ToolCalls: []ToolCall{{ID: "next-read", Name: "read", Arguments: string(args)}}}, err
					}
					if calls != 2 {
						t.Fatal("ordinary completion requested another report round")
					}
					var result ToolResult
					if err := json.Unmarshal([]byte(lastConversationMessage(request).Content), &result); err != nil {
						return ModelResponse{}, err
					}
					raw, err := json.Marshal(map[string]Result{"trace_result": {Status: "success", Summary: "Queued observation retained", EvidenceIDs: []string{"root-proof", result.EvidenceID}}})
					return ModelResponse{Content: string(raw)}, err
				}), "")
				if err != nil {
					t.Fatal(err)
				}
				created, err := a.Create("Retain the original observation and process queued work")
				if err != nil {
					t.Fatal(err)
				}
				before := rootReportClaim(t, a, created.Run.ID, false)
				if _, err := store.Update(created.Run.ID, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "report_delivery_error"
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "English report is missing", Remaining: map[string]int{"en": 1}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := a.QueueMessage(created.Run.ID, kind, "QUEUED ROOT WORK"); err != nil {
					t.Fatal(err)
				}
				after, err := a.Run(context.Background(), created.Run.ID)
				if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || calls != 2 || after.HasPendingInput() || reportDeliveryPending(&after) || after.Result.Status != "success" || after.Result.CleanupStatus != "unknown" {
					t.Fatalf("ordinary recovery failed: run=%+v result=%+v calls=%d err=%v", after.Run, after.Result, calls, err)
				}
				if len(after.Actions) != 2 || valueHash(after.Actions[0]) != valueHash(before.Actions[0]) || after.Actions[1].CallID != "next-read" || after.Actions[1].Status != "completed" || after.ReportDelivery == nil || after.ReportDelivery.Error != "English report is missing" || after.ReportDelivery.Remaining["en"] != 1 || store.ReportFilesComplete(&after) {
					t.Fatalf("recovery replayed work or invented report delivery: actions=%+v delivery=%+v", after.Actions, after.ReportDelivery)
				}
				messages := 0
				for _, message := range after.Messages {
					if message.Role == "user" && message.Content == "QUEUED ROOT WORK" {
						messages++
					}
				}
				if messages != 1 {
					t.Fatalf("queued input appended %d times", messages)
				}
				if _, err := a.Run(context.Background(), created.Run.ID); err == nil || calls != 2 {
					t.Fatal("completed recovery restarted without input")
				}
			})
		}
	}
}

func TestRootReportResumePreservesMissingAndCorruptFileDiagnostics(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, damage := range []string{"missing", "corrupt"} {
			t.Run(backend+"/"+damage, func(t *testing.T) {
				store, _ := u7Store(t, backend)
				calls := 0
				a, err := New(store, settlementProviderFunc(func(context.Context, ModelRequest) (ModelResponse, error) {
					calls++
					t.Fatal("report file damage requested a model round")
					return ModelResponse{}, nil
				}), "")
				if err != nil {
					t.Fatal(err)
				}
				created, err := a.Create("Retain a saved report")
				if err != nil {
					t.Fatal(err)
				}
				before := rootReportClaim(t, a, created.Run.ID, true)
				if len(before.Reports) == 0 || len(before.Reports[len(before.Reports)-1].Files) != 2 {
					t.Fatal("fixture lacks pinned bilingual files")
				}
				ref := before.Reports[len(before.Reports)-1].Files[1]
				path := filepath.Join(store.root, "artifacts", ref.Hash)
				if _, err := store.Update(created.Run.ID, func(s *Snapshot) error {
					s.Run.Status, s.Run.PauseReason = StatusPaused, "report_delivery_error"
					s.ReportDelivery = &ReportDeliveryState{Pending: true, Error: "saved report file is " + damage, Remaining: map[string]int{"files": 1}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				badBytes := bytes.Repeat([]byte{0xa5}, int(ref.Bytes))
				if damage == "missing" {
					err = os.Remove(path)
				} else {
					err = os.WriteFile(path, badBytes, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}

				after, err := a.Run(context.Background(), created.Run.ID)
				if err != nil || after.Run.Status != StatusCompleted || after.Run.PauseReason != "" || after.Result.Status != "success" || after.Result.CleanupStatus != "unknown" || calls != 0 || reportDeliveryPending(&after) || store.ReportFilesComplete(&after) != (damage == "missing") || valueHash(after.Reports) != valueHash(before.Reports) || workerBusinessSourceHash(&after) != workerBusinessSourceHash(&before) {
					t.Fatalf("damaged files became a completion gate or false delivery: run=%+v result=%+v err=%v", after.Run, after.Result, err)
				}
				if after.ReportDelivery.Error != "saved report file is "+damage || after.ReportDelivery.Remaining["files"] != 1 {
					t.Fatal("file diagnostics disappeared")
				}
				content, readErr := os.ReadFile(path)
				if readErr != nil || damage == "missing" && promptHash(string(content)) != ref.Hash || damage == "corrupt" && !bytes.Equal(content, badBytes) {
					t.Fatalf("ordinary save lost pinned bytes or overwrote corruption: %v", readErr)
				}
				repaired, err := store.RepairReportFiles(created.Run.ID)
				if err != nil || repaired != (damage == "missing") {
					t.Fatalf("explicit repair outcome: %t %v", repaired, err)
				}
				content, err = os.ReadFile(path)
				if err != nil || damage == "missing" && promptHash(string(content)) != ref.Hash || damage == "corrupt" && !bytes.Equal(content, badBytes) {
					t.Fatalf("explicit repair lost pinned bytes or overwrote corruption: %v", err)
				}
			})
		}
	}
}
