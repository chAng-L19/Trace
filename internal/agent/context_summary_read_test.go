package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSemanticSummarySessionReadPagesFollowReceiptSource(t *testing.T) {
	const thinking = "THINKING_BYTES_ONLY_HISTORICAL_123456789"
	const visible = "VISIBLE_ASSISTANT_PAGE_123456789"
	const ordinary = "ORDINARY_TOOL_PAGE_123456789"
	for _, targetKind := range []string{"read-receipt", "assistant-content", "ordinary-tool", "ordinary-read-receipt"} {
		t.Run(targetKind, func(t *testing.T) {
			a, store := newTestAgent(t, successProvider{})
			id := createTestRun(t, a)
			first := ToolCall{ID: "read-original", Name: "session_read", Arguments: `{"message_id":"original"}`}
			_, err := store.Update(id, func(s *Snapshot) error {
				s.Prompt = "fixture"
				s.Run.Status = StatusWaitingTool
				s.Run.Context = ContextConfig{WindowTokens: 16000, OutputReserve: 500, KeepRecentTokens: 100, CompactionMode: "semantic"}
				s.Messages = []Message{
					{ID: "goal", Role: "user", Content: "retain the exact original goal"},
					{ID: "original", Role: "assistant", Content: visible, Thinking: thinking},
					{ID: "ordinary-call", Role: "assistant", ToolCalls: []ToolCall{{ID: "ordinary-read", Name: "read", Arguments: `{"path":"ordinary"}`}}},
					{ID: "ordinary", Role: "tool", ToolCallID: "ordinary-read", Content: string(mustSummaryJSON(t, ToolResult{Stdout: string(mustSummaryJSON(t, map[string]string{"thinking": ordinary}))}))},
					{ID: "first-call", Role: "assistant", ToolCalls: []ToolCall{first}},
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			s, err := a.executeBuiltin(context.Background(), id, first)
			if err != nil || s.Actions[len(s.Actions)-1].Result.ExitCode != 0 {
				t.Fatalf("first real read: %v", err)
			}
			firstReceipt := s.Messages[len(s.Messages)-1]
			incrementalStart := len(s.Messages)
			source, payload := firstReceipt, thinking
			if targetKind == "assistant-content" {
				source, err = a.ReadMessage(id, "original")
				payload = visible
			} else if targetKind == "ordinary-tool" {
				source, err = a.ReadMessage(id, "ordinary")
				payload = ordinary
			}
			if err != nil {
				t.Fatal(err)
			}
			if targetKind == "ordinary-read-receipt" {
				call := ToolCall{ID: "read-ordinary-receipt", Name: "session_read", Arguments: `{"message_id":"ordinary"}`}
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Run.Status = StatusWaitingTool
					s.Messages = append(s.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{call}})
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				s, err = a.executeBuiltin(context.Background(), id, call)
				if err != nil || s.Actions[len(s.Actions)-1].Result.ExitCode != 0 {
					t.Fatalf("ordinary real read: %v", err)
				}
				source, payload = s.Messages[len(s.Messages)-1], ordinary
			}
			offset := strings.Index(source.Content, payload)
			if offset < 0 {
				t.Fatal("fixture source lacks page payload")
			}
			var encodedPages []string
			for i, span := range [][2]int{{0, len(payload)}, {0, 13}, {13, len(payload) - 13}} {
				call := ToolCall{ID: fmt.Sprintf("page-%d", i), Name: "session_read", Arguments: string(mustSummaryJSON(t, map[string]any{"message_id": source.ID, "offset": offset + span[0], "limit": span[1]}))}
				_, err = store.Update(id, func(s *Snapshot) error {
					s.Run.Status = StatusWaitingTool
					s.Messages = append(s.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{call}})
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				s, err = a.executeBuiltin(context.Background(), id, call)
				if err != nil || s.Actions[len(s.Actions)-1].Result.ExitCode != 0 {
					t.Fatalf("real page read: %v", err)
				}
				result := s.Actions[len(s.Actions)-1].Result
				var page map[string]json.RawMessage
				if err := json.Unmarshal([]byte(result.Stdout), &page); err != nil {
					t.Fatal(err)
				}
				var encoded string
				if err := json.Unmarshal(page["data_base64"], &encoded); err != nil {
					t.Fatal(err)
				}
				decoded, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil || string(decoded) != payload[span[0]:span[0]+span[1]] {
					t.Fatal("normal session_read page changed")
				}
				encodedPages = append(encodedPages, encoded)
				if targetKind == "read-receipt" {
					original, err := a.ReadMessage(id, "original")
					if err != nil {
						t.Fatal(err)
					}
					projectedSource := source
					projectedSource.Content = summaryReadContent(source.Content, &original)
					projectedPage := summaryReadPageContent(s.Messages[len(s.Messages)-1].Content, &projectedSource)
					var projectedResult ToolResult
					if err := json.Unmarshal([]byte(projectedPage), &projectedResult); err != nil {
						t.Fatal(err)
					}
					var metadata map[string]json.RawMessage
					if err := json.Unmarshal([]byte(projectedResult.Stdout), &metadata); err != nil {
						t.Fatal(err)
					}
					if _, ok := metadata["data_base64"]; ok || !strings.Contains(projectedPage, "session_read_source_view") || !strings.Contains(projectedPage, "original page bytes omitted") {
						t.Fatal("page projection forwarded original bytes or lacked a distinct source view")
					}
					for key, raw := range page {
						if key != "data_base64" && string(metadata[key]) != string(raw) {
							t.Fatalf("original page locator changed: %s", key)
						}
					}
				}
			}
			s, err = store.Update(id, func(s *Snapshot) error {
				s.Messages = append(s.Messages, Message{ID: "next", Role: "user", Content: "continue"})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger := string(mustSummaryJSON(t, s.Messages)) + string(mustSummaryJSON(t, s.Actions))
			_, _, _, err = projectSemanticContextMode(&s, nil, "", true)
			var plan *summaryNeeded
			if !errors.As(err, &plan) || len(plan.record.SourceMessageIDs) != len(s.Messages)-1 {
				t.Fatalf("complete read/page groups cannot advance: %v", err)
			}
			target := len(s.Messages) - 1
			incremental, cut := summaryInput(&s, "previous summary", incrementalStart, []int{target}, target, 15500)
			if cut != target {
				t.Fatal("incremental summary lost the earlier receipt source")
			}
			for _, view := range []string{plan.messages[1].Content, incremental[1].Content} {
				if strings.Contains(view, thinking) {
					t.Fatal("historical thinking leaked as plaintext")
				}
				for _, encoded := range encodedPages {
					if strings.Contains(view, encoded) != (targetKind != "read-receipt") {
						t.Fatalf("page provenance mismatch for %s", targetKind)
					}
				}
				if targetKind == "read-receipt" && (!strings.Contains(view, "summary_view") || !strings.Contains(view, "source_sha256") || !strings.Contains(view, `"next_offset":`)) {
					t.Fatal("projected page lost its original locators or view label")
				}
			}
			persisted, err := store.Load(id)
			if err != nil || ledger != string(mustSummaryJSON(t, s.Messages))+string(mustSummaryJSON(t, s.Actions)) || ledger != string(mustSummaryJSON(t, persisted.Messages))+string(mustSummaryJSON(t, persisted.Actions)) {
				t.Fatal("summary changed original messages or action receipts")
			}
		})
	}
}
