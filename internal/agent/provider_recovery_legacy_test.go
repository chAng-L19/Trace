package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProviderLegacyLengthRecoveryReopen(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, state := range []string{"transient", "pending", "pending-run"} {
			for _, kind := range []string{"no-usage", "no-limit", "at-limit", "below-limit", "zero", "inconsistent", "overflow"} {
				t.Run(backend+"/"+state+"/"+kind, func(t *testing.T) {
					store, _ := u7Store(t, backend)
					a, err := New(store, successProvider{}, "")
					if err != nil {
						t.Fatal(err)
					}
					id, summary := pendingRecovery(t, a, store)
					_, err = store.Update(id, func(s *Snapshot) error {
						s.Run.Status, s.Run.PauseReason = StatusRunning, ""
						s.Requests[0].MaxOutputTokens = 20
						r := &s.Responses[0]
						r.Error = "model stopped with reason: length"
						r.Response = ModelResponse{StopReason: "length", ToolCalls: []ToolCall{{ID: "never-execute", Name: "write", Arguments: "{"}}}
						switch kind {
						case "no-limit":
							s.Requests[0].MaxOutputTokens = 0
						case "at-limit":
							r.Response.Usage = &TokenUsage{OutputTokens: int64Pointer(20)}
						case "below-limit":
							r.Response.Usage = &TokenUsage{OutputTokens: int64Pointer(3)}
						case "zero":
							r.Response.Usage = &TokenUsage{OutputTokens: int64Pointer(0)}
						case "inconsistent":
							r.Response.Usage = &TokenUsage{InputTokens: int64Pointer(100), OutputTokens: int64Pointer(3), TotalTokens: int64Pointer(8)}
						case "overflow":
							r.Response = ModelResponse{Diagnostics: &ModelDiagnostics{FailureReason: string(providerOverflow)}}
							r.Error = "context_length_exceeded"
						}
						if state == "transient" {
							s.Compactions[0].Status = "failed"
							s.Responses = append(s.Responses, ResponseRecord{RequestID: summary.ID, Error: "temporary stream drop", Response: ModelResponse{Diagnostics: &ModelDiagnostics{FailureReason: string(providerTransient)}}})
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					if err = store.Close(); err != nil {
						t.Fatal(err)
					}
					reopened, err := NewStore(store.root)
					if err != nil {
						t.Fatal(err)
					}
					defer reopened.Close()
					p := &modelRetryProvider{responses: []ModelResponse{{Content: "Compact preserved historical observations.", StopReason: "stop"}, {Content: "done", StopReason: "stop"}}}
					restarted, err := New(reopened, p, "")
					if err != nil {
						t.Fatal(err)
					}
					restarted.registry = a.registry
					before, err := reopened.Load(id)
					if err != nil {
						t.Fatal(err)
					}
					allow := kind == "below-limit" || kind == "zero" || kind == "overflow"
					want := "length_usage_unknown"
					if kind == "no-limit" {
						want = "length_limit_unknown"
					} else if kind == "at-limit" {
						want = "length_output_limit"
					} else if allow {
						want = lengthBelowLimit
					}
					wantError := errProviderRecoveryLedger.Error() + ": " + want + "; original length response does not admit compaction"
					if !allow {
						projection, loadErr := reopened.Load(id)
						if loadErr != nil {
							t.Fatal(loadErr)
						}
						if admissionErr := providerRecoveryProjectionError(&projection); !errors.Is(admissionErr, errProviderRecoveryLedger) || admissionErr.Error() != wantError {
							t.Fatalf("legacy projection lost typed admission error: %v", admissionErr)
						}
					}
					var s Snapshot
					if state == "pending-run" {
						s, err = restarted.Run(context.Background(), id)
						if err == nil || len(s.Requests) != 2 || len(p.requests) != 0 || s.Run.Status != StatusFailed {
							t.Fatalf("unconfirmed pending summary was replayed on run restart: %v", err)
						}
					} else if state == "transient" {
						s, err = restarted.Run(context.Background(), id)
						wantRequests := 2
						if allow {
							wantRequests = 4
						}
						if len(s.Requests) != wantRequests || (err == nil) != allow {
							t.Fatalf("legacy retry admission: requests=%d allow=%v err=%v", len(s.Requests), allow, err)
						}
					} else {
						var providerErr error
						if kind == "overflow" {
							providerErr = &ProviderHTTPError{StatusCode: 400, Body: "context_length_exceeded"}
						}
						var retry bool
						s, retry, err = restarted.recoverProviderContext(context.Background(), id, before.Requests[0], before.Responses[0].Response, providerErr)
						if retry != allow || (err == nil) != allow || len(s.Requests) != 2 {
							t.Fatalf("legacy pending admission: retry=%v requests=%d err=%v", retry, len(s.Requests), err)
						}
					}
					if !allow {
						if len(p.requests) != 0 || len(s.Requests) != len(before.Requests) || s.Run.Status != StatusFailed || s.Run.PauseReason != "" {
							t.Fatalf("old length changed provider budget or terminal state: status=%s calls=%d requests=%d err=%v", s.Run.Status, len(p.requests), len(s.Requests), err)
						}
						if err == nil || s.Run.Error != wantError {
							t.Fatalf("legacy rejection reason lost: run=%q err=%v", s.Run.Error, err)
						}
						// Run reconstructs persisted errors and may join the same cause.
						// Direct pending recovery retains its in-process error chain.
						if state == "pending" && !errors.Is(err, errProviderRecoveryLedger) {
							t.Fatalf("pending recovery lost typed admission error: %v", err)
						}
						for _, reason := range strings.Split(err.Error(), "\n") {
							if reason != wantError {
								t.Fatalf("unexpected legacy rejection cause: %v", err)
							}
						}
					}
					if len(s.Actions)+len(pendingToolCalls(&s)) != 0 || messageHash(s.Messages[:len(before.Messages)]) != messageHash(before.Messages) {
						t.Fatal("old attempt replayed tools or changed original history")
					}
					if kind != "overflow" {
						r := s.Responses[0]
						if r.Response.Diagnostics == nil || r.Response.Diagnostics.FailureReason != want || !strings.Contains(r.Error, want) || len(r.Response.ToolCalls) != 1 {
							t.Fatalf("legacy origin diagnostic not preserved: %+v", r)
						}
					}
					persisted, loadErr := reopened.Load(id)
					if loadErr != nil || len(persisted.Requests) != len(s.Requests) || len(persisted.Actions) != 0 || persisted.Responses[0].Error != s.Responses[0].Error || persisted.Run.Status != s.Run.Status || persisted.Run.Error != s.Run.Error || persisted.Run.PauseReason != s.Run.PauseReason {
						t.Fatalf("legacy decision not committed: %v", loadErr)
					}
				})
			}
		}
	}
}
