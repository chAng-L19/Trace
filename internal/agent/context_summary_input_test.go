package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSemanticSummaryViewKeepsSourceAndClosedBatches(t *testing.T) {
	const secret = "sensitive-key-at-the-byte-boundary"
	bulk := strings.Repeat("测", 6000)
	result, err := json.Marshal(map[string]any{
		"stdout":    `{"a":"` + bulk + `","state":"nested-error","z":"` + bulk + `"}`,
		"stderr":    strings.Repeat("d", 990) + bulk + secret + "final diagnostic",
		"exit_code": -1, "worker_outcome_uncertain": true, "evidence_id": "evidence-1",
		"artifacts":  []ArtifactRef{{Hash: "artifact-1", Preview: &ArtifactPreview{Path: "archive/path", Head: ArtifactPreviewPart{Text: bulk}}}},
		"mcp_result": map[string]any{"content": []string{bulk}, "isError": true, "vendor_state": "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := Snapshot{Prompt: "system", Run: Run{ID: "source", Context: ContextConfig{WindowTokens: 22000, OutputReserve: 500, KeepRecentTokens: 100}}, projectionMask: contextRedactor([]string{secret})}
	s.Messages = []Message{
		{Role: "user", Content: "earlier request"}, {Role: "assistant", Content: "earlier answer"},
		{Role: "user", Content: "exact request <&>\n\"保留原文\"", Attachments: []InputAttachment{{ID: "file-1", Hash: "file-hash", Name: "source.txt"}}},
		{Role: "assistant", Content: "visible progress", Thinking: "private thinking" + bulk, ToolCalls: []ToolCall{{ID: "one", Name: "read", Arguments: `{"arg":"` + strings.Repeat("d", 985) + secret + bulk + `"}`}, {ID: "two", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "two", Content: "observed two"}, {Role: "tool", ToolCallID: "one", Content: string(result)},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "tail", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "tail", Content: "unmodified latest observation"},
	}
	assignMessageIDs(&s)
	original := messageHash(s.Messages)
	_, _, _, err = projectContext(&s, nil, "")
	var plan *summaryNeeded
	if !errors.As(err, &plan) {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.record.SourceMessageIDs) != 6 || plan.record.FirstKeptMessageID != s.Messages[6].ID || plan.record.SourceHash != messageHash(s.Messages[:6]) || plan.recovery.SourceHash != original {
		t.Fatalf("source/cut mismatch: %+v", plan.record)
	}
	view := plan.messages[1].Content
	for _, want := range []string{s.Messages[2].Content, "visible progress", "file-hash", "[call one read]", "[call two read]", "tool_call_id=one", "tool_call_id=two", s.Messages[5].ID, `"exit_code":-1`, `"worker_outcome_uncertain":true`, "nested-error", "final diagnostic", "evidence-1", "artifact-1", "archive/path", `"isError":true`, "unknown", "[redacted]", "bytes omitted"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q", want)
		}
	}
	heading := strings.Index(view, "Current turn prefix (original user message_id="+s.Messages[2].ID)
	if heading <= strings.Index(view, "earlier answer") || heading >= strings.Index(view, s.Messages[2].Content) {
		t.Fatal("turn prefix not distinct from earlier history")
	}
	for _, bad := range []string{"private thinking", "sensitive-key", bulk, "unmodified latest observation"} {
		if strings.Contains(view, bad) {
			t.Errorf("summary leaked %q", summaryExcerpt(bad))
		}
	}
	if !utf8.ValidString(view) || EstimateContextTokens(plan.messages, nil) > plan.record.InputBudget || messageHash(s.Messages) != original || wireMessages(s.Messages)[3].Thinking != s.Messages[3].Thinking {
		t.Fatal("summary changed the archive, reasoning protocol or budget")
	}
	plan.record.ID, plan.record.Status, plan.record.Summary = "summary", "completed", "Historical observations; the first result is uncertain."
	s.Compactions = append(s.Compactions, plan.record)
	live, _, _, err := projectContext(&s, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic summary, both original users, and the complete retained tail.
	if len(live) != 6 || live[2].Content != s.Messages[0].Content || live[3].Content != s.Messages[2].Content || live[3].Attachments[0].Hash != "file-hash" || live[4].ToolCalls[0].ID != "tail" || live[5].ToolCallID != "tail" {
		t.Fatal("continuation lost original user or split the retained group")
	}
}

func TestSemanticSummaryInputUsesWireBudgetAtClosedCut(t *testing.T) {
	s := Snapshot{Messages: []Message{{ID: "user", Role: "user", Content: "exact"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "pair", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "pair", Content: strings.Repeat("<&>\u2028\\\"中", 40)}, {Role: "user", Content: "next"}}}
	ends := []int{1, 3}
	full, end := summaryInput(&s, "prior", 0, ends, 3, 1<<20)
	if end != 3 {
		t.Fatal("full pair missing")
	}
	exact := EstimateContextTokens(full, nil)
	for _, tc := range []struct{ budget, cut int }{{exact, 3}, {exact - 1, 1}} {
		messages, cut := summaryInput(&s, "prior", 0, ends, 3, tc.budget)
		if cut != tc.cut || EstimateContextTokens(messages, nil) > tc.budget {
			t.Fatalf("budget=%d cut=%d size=%d", tc.budget, cut, EstimateContextTokens(messages, nil))
		}
	}
	// A later incremental prefix may start mid-turn; it still names the original user.
	s.Messages[3].Role = "assistant"
	messages, cut := summaryInput(&s, "prior", 1, []int{3}, 3, 1<<20)
	if cut != 3 || !strings.Contains(messages[1].Content, "Current turn prefix (original user message_id=user") || !strings.Contains(messages[1].Content, "prior") {
		t.Fatal("incremental split lost its original turn")
	}
}

func BenchmarkSemanticCutSearch(b *testing.B) {
	for _, n := range []int{128, 512, 2048} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := Snapshot{Prompt: "system", Run: Run{ID: "bench", Context: ContextConfig{WindowTokens: n * 400, OutputReserve: 500, KeepRecentTokens: 100}}}
			s.Messages = []Message{{Role: "user", Content: "keep constraints"}}
			for i := 0; i < n; i++ {
				s.Messages = append(s.Messages, Message{Role: "assistant", Content: "observed", Thinking: strings.Repeat("x", 1000)})
			}
			assignMessageIDs(&s)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _, _, err := projectSemanticContextMode(&s, nil, "", false)
				plan, ok := err.(*summaryNeeded)
				if !ok || len(plan.record.SourceMessageIDs) != n {
					b.Fatalf("cut: %v", err)
				}
			}
		})
	}
}
