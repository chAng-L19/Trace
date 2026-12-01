package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run through the real pi scheduler: the first report requires translation,
// input arrives during that request, and only the next business turn may read it.
func TestU7ReportDeliveryDefersBusinessInputs(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, input := range []string{"follow_up", "worker_local", "worker_child"} {
			for _, retry := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/retry=%t", backend, input, retry), func(t *testing.T) {
					store, _ := u7Store(t, backend)
					dir := t.TempDir()
					original, next := filepath.Join(dir, "original.txt"), filepath.Join(dir, "next.txt")
					for path, text := range map[string]string{original: "u7-original-marker", next: "u7-next-marker"} {
						if err := os.WriteFile(path, []byte(text), 0600); err != nil {
							t.Fatal(err)
						}
					}
					follow := "After the report, read the new file " + next
					steer := "Keep both observations distinct in the next business reply."
					var a *Agent
					var receiver, sender, to string
					calls, nextBusiness := 0, 4
					if retry {
						nextBusiness++
					}
					checkInput := func(delivered bool) error {
						s, err := store.Load(receiver)
						if err != nil {
							return err
						}
						if input == "follow_up" {
							if len(s.Mailbox) != 2 {
								return fmt.Errorf("mailbox lost input: %d", len(s.Mailbox))
							}
							for _, q := range s.Mailbox {
								if q.ConsumedAt.IsZero() == delivered {
									return fmt.Errorf("input prematurely consumed or not consumed: %+v", q)
								}
							}
						} else {
							root, err := store.Observe(sender)
							if err != nil {
								return err
							}
							matched := 0
							for _, message := range root.WorkerMessages {
								if message.From == "parent" && message.To == to && message.Content == follow {
									matched++
									if message.Delivered != delivered {
										return fmt.Errorf("business input acknowledgement mismatch: %+v", message)
									}
								}
							}
							if matched != 1 {
								return fmt.Errorf("business input registered %d times", matched)
							}
						}
						count := 0
						for _, m := range s.Messages {
							if m.Role == "user" && strings.Contains(m.Content, follow) {
								count++
							}
						}
						want := 0
						if delivered {
							want = 1
						}
						if count != want {
							return fmt.Errorf("business input appended %d times, want %d", count, want)
						}
						return nil
					}
					read := func(id, path string) ModelResponse {
						args, _ := json.Marshal(map[string]string{"path": path})
						return ModelResponse{ToolCalls: []ToolCall{{ID: id, Name: "read", Arguments: string(args)}}}
					}
					provider := settlementProviderFunc(func(_ context.Context, r ModelRequest) (ModelResponse, error) {
						calls++
						if calls == 1 {
							return read("original-read", original), nil
						}
						if calls == 2 {
							return ModelResponse{Content: "原始文件已经返回预期标记，保留这次读取的来源与清理状态。"}, nil
						}
						if calls >= 3 && calls < nextBusiness {
							if len(r.Tools) != 0 {
								return ModelResponse{}, fmt.Errorf("report request exposed tools")
							}
							if calls == 3 {
								if input == "follow_up" {
									if _, err := a.QueueMessage(receiver, "steer", steer); err != nil {
										return ModelResponse{}, err
									}
									if _, err := a.QueueMessage(receiver, "follow_up", follow); err != nil {
										return ModelResponse{}, err
									}
								} else if _, err := a.SendWorkerMessage(sender, "parent", to, follow); err != nil {
									return ModelResponse{}, err
								}
							}
							// Exercise an external delivery attempt, too: it must not ack
							// the sender while this receiver is still translating.
							if err := a.DeliverWorkerMessages(receiver); err != nil {
								return ModelResponse{}, err
							}
							if err := checkInput(false); err != nil {
								return ModelResponse{}, err
							}
							for _, m := range r.Messages {
								if m.Role == "user" && strings.Contains(m.Content, follow) {
									return ModelResponse{}, fmt.Errorf("business input leaked into translation request")
								}
							}
							if retry && calls == 3 {
								return ModelResponse{Content: "English translation remains pending."}, nil
							}
							return u7TranslationResponse(r)
						}
						if calls == nextBusiness {
							if len(r.Tools) == 0 {
								return ModelResponse{}, fmt.Errorf("business continuation still has report-only tools")
							}
							if err := checkInput(true); err != nil {
								return ModelResponse{}, err
							}
							s, err := store.Load(receiver)
							if err != nil {
								return ModelResponse{}, err
							}
							complete := false
							for _, report := range s.Reports {
								complete = complete || report.Kind == "final" && report.TranslationStatus == "complete"
							}
							if reportDeliveryPending(&s) || !complete {
								return ModelResponse{}, fmt.Errorf("new business started before report delivery completed")
							}
							seenFollow, seenSteer := false, input != "follow_up"
							for _, m := range r.Messages {
								seenFollow = seenFollow || m.Role == "user" && strings.Contains(m.Content, follow)
								seenSteer = seenSteer || m.Role == "user" && m.Content == steer
							}
							if !seenFollow || !seenSteer {
								return ModelResponse{}, fmt.Errorf("queued inputs did not reach next business request")
							}
							return read("next-read", next), nil
						}
						if calls == nextBusiness+1 {
							body := ReportText{ZhCN: "原文件与新增文件均已读取，分别保留两次观察来源。新增指令在首份报告交付后执行，清理状态仍待独立核对。", En: "Both the original and additional files were read, retaining separate observation sources. The additional instruction ran after delivery of the first report. Cleanup remains independently unverified."}
							raw, _ := json.Marshal(map[string]any{"trace_report": body})
							return ModelResponse{Content: "已读取新增文件并保留原始读取记录。\n\n```json\n" + string(raw) + "\n```"}, nil
						}
						return ModelResponse{}, fmt.Errorf("unexpected request %d", calls)
					})
					var err error
					a, err = New(store, provider, "")
					if err != nil {
						t.Fatal(err)
					}
					a.SetSuccessContains("u7-original-marker")
					// The receiver executes reads; routing/report-only assertions
					// remain independent of root orchestration policy.
					run, err := a.CreateConfigured("Read the original file, then deliver its bilingual report.", RunConfiguration{role: "worker", ReportPolicy: "all"})
					if err != nil {
						t.Fatal(err)
					}
					receiver, sender, to = run.Run.ID, run.Run.ID, "parent"
					if input == "worker_child" {
						parent, err := a.Create("Parent message routing")
						if err != nil {
							t.Fatal(err)
						}
						sender, to = parent.Run.ID, "worker"
						if _, err = store.Update(receiver, func(s *Snapshot) error {
							s.Run.ParentRunID, s.Run.ParentTaskID = sender, "task"
							s.RootContract = nil
							s.WorkerContext = &WorkerContext{RunID: receiver, ParentRunID: sender, TaskID: "task", WorkerID: to}
							return nil
						}); err != nil {
							t.Fatal(err)
						}
						if _, err = store.Update(sender, func(s *Snapshot) error {
							s.Run.Status = StatusRunning
							s.Plan.Tasks = []PlanTask{{ID: "task", Goal: run.Run.Goal, Status: "running", WorkerID: to, ChildRunID: receiver, LeaseUntil: time.Now().Add(time.Hour)}}
							s.Workers = []AgentWorker{{ID: to, TaskID: "task", RunID: receiver, Visit: 1, Status: "running", CleanupStatus: "pending"}}
							return nil
						}); err != nil {
							t.Fatal(err)
						}
						// This test owns the existing child execution, as a dispatched
						// worker agent does; it does not ask the parent to resume it.
						a.workerRunID, a.workerVisit = receiver, 1
					}
					s, err := a.Run(context.Background(), receiver)
					if retry {
						if err != nil || !reportDeliveryBlocked(&s) || s.Run.PauseReason != "report_delivery_no_progress" || calls != 3 {
							t.Fatalf("unchanged delivery did not stop: %+v calls=%d err=%v", s.Run, calls, err)
						}
						if err := checkInput(false); err != nil {
							t.Fatal(err)
						}
						s, err = a.Run(context.Background(), receiver)
						if input != "worker_child" {
							if err != nil || s.Run.Status != StatusCompleted || s.Result.Status != "success" || calls != nextBusiness-1 || len(s.Actions) != 1 || reportDeliveryPending(&s) {
								t.Fatalf("explicit root report resume executed business: %+v calls=%d actions=%d err=%v", s.Run, calls, len(s.Actions), err)
							}
							if err := checkInput(false); err != nil {
								t.Fatal(err)
							}
							return
						}
					}
					if err != nil {
						t.Fatal(err)
					}
					if err != nil || s.Run.Status != StatusCompleted || s.Result.Status != "success" || calls != nextBusiness+1 || len(s.Actions) != 2 || reportDeliveryPending(&s) {
						t.Fatalf("continuation: %+v result=%+v calls=%d actions=%d err=%v", s.Run, s.Result, calls, len(s.Actions), err)
					}
					if err := checkInput(true); err != nil {
						t.Fatal(err)
					}
					for i, id := range []string{"original-read", "next-read"} {
						if s.Actions[i].CallID != id || s.Actions[i].Status != "completed" || s.Actions[i].Result == nil || s.Actions[i].Result.ExitCode != 0 {
							t.Fatalf("read replayed, reordered or failed: %+v", s.Actions)
						}
					}
				})
			}
		}
	}
}

// Force the observation/commit interleaving without sleeps: the caller holds a
// pre-delivery sender projection while the receiver enters report-only mode.
func TestU7WorkerInboxStaleObservationDoesNotAcknowledge(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, _ := u7Store(t, backend)
			a, err := New(store, successProvider{}, "")
			if err != nil {
				t.Fatal(err)
			}
			parent, err := a.Create("sender")
			if err != nil {
				t.Fatal(err)
			}
			child, err := a.Create("receiver")
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(parent.Run.ID, func(s *Snapshot) error { s.Workers = []AgentWorker{{ID: "worker", RunID: child.Run.ID}}; return nil })
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.SendWorkerMessage(parent.Run.ID, "parent", "worker", "read the next file"); err != nil {
				t.Fatal(err)
			}
			stale, err := store.Observe(parent.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(child.Run.ID, func(s *Snapshot) error {
				s.ReportDelivery = &ReportDeliveryState{Pending: true}
				s.Run.Status = StatusRunning
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = a.deliverWorkerInbox(child.Run.ID, parent.Run.ID, "worker", stale); err != nil {
				t.Fatal(err)
			}
			root, _ := store.Observe(parent.Run.ID)
			receiver, _ := store.Load(child.Run.ID)
			if root.WorkerMessages[0].Delivered || len(receiver.Messages) != 0 {
				t.Fatal("stale delivery acknowledged a receiver that deferred input")
			}
			_, err = store.Update(child.Run.ID, func(s *Snapshot) error { s.ReportDelivery.Pending = false; return nil })
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err = a.deliverWorkerInbox(child.Run.ID, parent.Run.ID, "worker", stale); err != nil {
					t.Fatal(err)
				}
			}
			root, _ = store.Observe(parent.Run.ID)
			receiver, _ = store.Load(child.Run.ID)
			if !root.WorkerMessages[0].Delivered || len(receiver.Messages) != 1 {
				t.Fatal("post-report delivery was lost or duplicated")
			}
		})
	}
}

func TestReportDeliveryProjectsOnlyPendingSourceFacts(t *testing.T) {
	s := Snapshot{
		Run:            Run{ID: "delivery-projection", Goal: "preserve the exact goal", Status: StatusRunning, Context: DefaultContextConfig()},
		Prompt:         "fixture system",
		ReportDelivery: &ReportDeliveryState{Pending: true},
		Result:         Result{Status: "incomplete", CleanupStatus: "not_checked", Summary: "Fixed business conclusion", Report: &ReportText{ZhCN: u7Text.ZhCN}, ReproductionSteps: []string{"exact-command --proof VALUE"}},
		Findings:       []Finding{{ID: "complete-finding", Title: "Complete document", Report: &ReportText{ZhCN: u7Text.ZhCN, En: u7Text.En}}},
		Messages: []Message{
			{Role: "user", Content: "preserve the exact goal"},
			{Role: "user", Content: "keep exact constraint VALUE"},
			{Role: "tool", Content: strings.Repeat("UNRELATED_HISTORY_SENTINEL", 1000)},
			{Role: "assistant", Content: "UNRELATED_ASSISTANT_SENTINEL"},
			{Role: "user", Content: reportDeliveryInstruction + "STALE_DELIVERY_SENTINEL"},
		},
	}
	resultValidationSource(t, &s, "required-proof", "read", "builtin", "EXACT_NEEDED_PROOF")
	resultValidationSource(t, &s, "background-observation", "read", "builtin", strings.Repeat("UNRELATED_EVIDENCE_SENTINEL", 5000))
	s.Result.EvidenceIDs = []string{"required-proof"}
	s.Responses = append(s.Responses, ResponseRecord{Error: "delivery tool call rejected"})
	documents := pendingReportDocuments(&s)
	if len(documents) != 1 || documents[0].Kind != "final" || len(documents[0].MissingLanguages) != 1 || documents[0].MissingLanguages[0] != "en" || documents[0].Existing.ZhCN != u7Text.ZhCN {
		t.Fatalf("completed unit was lost or resubmitted: %+v", documents)
	}
	s.ReportDelivery.DocumentsDigest = valueHash(documents)
	before := valueHash(s)
	messages, estimate, compaction, err := projectReportDeliveryContext(&s)
	if err != nil || compaction != "" || estimate != EstimateContextTokens(messages, nil) || valueHash(s) != before {
		t.Fatalf("delivery projection mutated source state or accounting: %v", err)
	}
	wire := ""
	for _, message := range messages {
		wire += message.Content
		if len(message.ToolCalls) != 0 {
			t.Fatal("delivery projection contains a tool call")
		}
	}
	for _, want := range []string{s.Run.Goal, "keep exact constraint VALUE", "exact-command --proof VALUE", "EXACT_NEEDED_PROOF", documents[0].SourceDigest, s.ReportDelivery.DocumentsDigest, "delivery tool call rejected"} {
		if !strings.Contains(wire, want) {
			t.Fatalf("required fact missing: %s", want)
		}
	}
	for _, sentinel := range []string{"UNRELATED_HISTORY_SENTINEL", "UNRELATED_ASSISTANT_SENTINEL", "STALE_DELIVERY_SENTINEL", "UNRELATED_EVIDENCE_SENTINEL"} {
		if strings.Contains(wire, sentinel) {
			t.Fatalf("irrelevant history leaked: %s", sentinel)
		}
	}
	// Source changes invalidate the document identity and do not carry old prose.
	s.Result.Report.SourceDigest = documents[0].SourceDigest
	s.Result.Summary = "Changed business conclusion"
	changed := pendingReportDocuments(&s)
	if len(changed) != 1 || changed[0].SourceDigest == documents[0].SourceDigest || changed[0].Existing.ZhCN != "" {
		t.Fatal("changed source retained an old translation")
	}
	s.Run.Context = ContextConfig{WindowTokens: 500, OutputReserve: 100, CompactionMode: "semantic"}
	if _, _, _, err := projectReportDeliveryContext(&s); err == nil {
		t.Fatal("oversized necessary facts escaped the existing context budget")
	}
}

func TestReportDeliveryNaturalConclusionPreservesObservationFacts(t *testing.T) {
	s := Snapshot{
		Run:            Run{ID: "natural-delivery", Goal: "Explain the observed file contents", Status: StatusCompleted, Context: DefaultContextConfig()},
		Prompt:         "fixture system",
		ReportDelivery: &ReportDeliveryState{Pending: true},
		Messages:       []Message{{Role: "user", Content: "Explain the observed file contents"}},
	}
	resultValidationSource(t, &s, "first-observation", "read", "builtin", "NATURAL_OBSERVATION_ALPHA")
	resultValidationSource(t, &s, "second-observation", "read", "builtin", "NATURAL_OBSERVATION_BETA")
	arguments := `{"path":"observed.txt","offset":17,"limit":23}`
	s.Actions[0].Arguments = arguments
	s.Responses[0].Response.ToolCalls[0].Arguments = arguments
	s.Messages = append(s.Messages, Message{Role: "assistant", Content: "The two observed files contain different values; the original readings establish the difference."})
	refreshResult(&s)
	if len(s.Requirements)+len(s.Checks)+len(s.Findings)+len(s.Result.EvidenceIDs)+len(s.Result.SupportingEvidenceIDs)+len(s.Result.ArtifactEvidenceIDs)+len(s.Result.Answers) != 0 || s.RootContract != nil || s.Run.SuccessContains != "" {
		t.Fatal("natural-language fixture acquired structured acceptance or evidence references")
	}
	documents := pendingReportDocuments(&s)
	candidates := deliveryReportCandidates(&s)
	if len(documents) != 1 || len(candidates) != 1 || documents[0].Kind != "final" || len(documents[0].Facts) != 2 || documents[0].SourceDigest != candidates[0].digest() || valueHash(documents[0].Source) != valueHash(candidates[0].source) {
		t.Fatalf("uncited observations or their source binding were lost: %+v", documents)
	}
	for i, fact := range documents[0].Facts {
		if verifyEvidence(&s, &s.Evidence[i]) != "verified" || fact.ID != s.Evidence[i].ID || fact.Content != s.Evidence[i].Content || fact.Hash != s.Evidence[i].ContentHash || fact.Tool != s.Actions[i].Name || fact.Arguments != s.Actions[i].Arguments {
			t.Fatal("delivery lost the verified observation or its exact call arguments")
		}
	}
	s.ReportDelivery.DocumentsDigest = valueHash(documents)
	before := valueHash(s)
	messages, _, _, err := projectReportDeliveryContext(&s)
	if err != nil || valueHash(s) != before {
		t.Fatalf("natural-language delivery failed or changed source state: %v", err)
	}
	wire := ""
	for _, message := range messages {
		wire += message.Content
	}
	for _, want := range []string{"NATURAL_OBSERVATION_ALPHA", "NATURAL_OBSERVATION_BETA"} {
		if !strings.Contains(wire, want) {
			t.Fatalf("natural-language delivery omitted observation: %s", want)
		}
	}
	// An original-prose citation still narrows facts without shrinking the manifest.
	s.Result.Summary += " Source: " + s.Evidence[0].ID
	cited := pendingReportDocuments(&s)
	if len(cited) != 1 || len(cited[0].Facts) != 1 || cited[0].Facts[0].ID != s.Evidence[0].ID || len(cited[0].Source.Evidence) != 2 {
		t.Fatal("original-prose citation failed to narrow facts independently of the manifest")
	}
	s.Result.Summary = documents[0].Original
	s.Run.Context = ContextConfig{WindowTokens: 500, OutputReserve: 100, CompactionMode: "semantic"}
	if _, _, _, err := projectReportDeliveryContext(&s); err == nil {
		t.Fatal("uncited necessary observations were silently dropped to fit the budget")
	}
}

func TestReportDeliveryPreservesCompletedSourceBoundLanguage(t *testing.T) {
	earlier := ReportText{SourceDigest: "same-source", ZhCN: u7Text.ZhCN}
	body := preserveReportLanguages(ReportText{SourceDigest: "same-source", En: u7Text.En}, earlier)
	if body.ZhCN != earlier.ZhCN || body.En != u7Text.En {
		t.Fatal("missing-language submission discarded an already complete language")
	}
	changed := preserveReportLanguages(ReportText{SourceDigest: "new-source", En: u7Text.En}, earlier)
	if changed.ZhCN != "" {
		t.Fatal("language was copied across different source identities")
	}
}
