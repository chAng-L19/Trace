package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSemanticSummarySessionReadOmitsEmbeddedThinking(t *testing.T) {
	for _, size := range []int{16, 6000, artifactThreshold * 3} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			a, store := newTestAgent(t, successProvider{})
			id := createTestRun(t, a)
			thinking := "EMBEDDED_THINKING_SENTINEL" + strings.Repeat("x", size)
			call := ToolCall{ID: "read-old", Name: "session_read", Arguments: `{"message_id":"original"}`}
			_, err := store.Update(id, func(s *Snapshot) error {
				s.Prompt = "fixture"
				s.Messages = []Message{{Role: "user", Content: "retain original goal"}, {ID: "original", Role: "assistant", Content: "visible original answer", Thinking: thinking}, {Role: "assistant", ToolCalls: []ToolCall{call}}}
				s.Run.Context = ContextConfig{WindowTokens: 8000, OutputReserve: 500, KeepRecentTokens: 100, CompactionMode: "semantic"}
				s.Run.Status = StatusWaitingTool
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			// Real builtin -> archiveOutput -> durable action and tool message.
			s, err := a.executeBuiltin(context.Background(), id, call)
			if err != nil || len(s.Actions) != 1 || s.Actions[0].Result.ExitCode != 0 {
				t.Fatalf("builtin: %v actions=%+v", err, s.Actions)
			}
			original, err := a.ReadMessage(id, "original")
			if err != nil || original.Thinking != thinking {
				t.Fatal("read archive lost thinking")
			}
			if size >= artifactThreshold && (s.Actions[0].Result.Stdout != "" || len(s.Actions[0].Result.Artifacts) == 0) {
				t.Fatal("fixture did not use real CAS")
			}
			// Read the receipt itself as well: only the known earlier read may
			// have its embedded Message projected; ordinary tool data stays data.
			firstReceiptID := s.Messages[len(s.Messages)-1].ID
			nestedCall := ToolCall{ID: "read-receipt", Name: "session_read", Arguments: string(mustSummaryJSON(t, map[string]string{"message_id": firstReceiptID}))}
			_, err = store.Update(id, func(s *Snapshot) error {
				s.Run.Status = StatusWaitingTool
				s.Messages = append(s.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{nestedCall}})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			s, err = a.executeBuiltin(context.Background(), id, nestedCall)
			if err != nil || len(s.Actions) != 2 {
				t.Fatalf("nested builtin: %v", err)
			}
			s.Messages = append(s.Messages, Message{Role: "user", Content: "next turn"})
			assignMessageIDs(&s)
			hash := messageHash(s.Messages)
			_, _, _, err = projectSemanticContextMode(&s, nil, "", true)
			var plan *summaryNeeded
			if !errors.As(err, &plan) {
				t.Fatalf("summary: %v", err)
			}
			view := plan.messages[1].Content
			if strings.Contains(view, "EMBEDDED_THINKING_SENTINEL") || strings.Contains(view, strings.Repeat("x", 200)) || !strings.Contains(view, "visible original answer") || !strings.Contains(view, "original") || !strings.Contains(view, "tool_call_id=read-old") || messageHash(s.Messages) != hash {
				t.Fatal("embedded reasoning leaked or source changed")
			}
			// Check the result itself, not only the earlier original message.
			var firstReceipt Message
			for _, m := range s.Messages {
				if m.ID == firstReceiptID {
					firstReceipt = m
					break
				}
			}
			tool := summaryMessage(firstReceipt, nil, &original)
			if strings.Contains(tool, "EMBEDDED_THINKING_SENTINEL") || !strings.Contains(tool, "visible original answer") {
				t.Fatal("read result projection is not reasoning-free")
			}
			for _, ref := range s.Actions[0].Result.Artifacts {
				if !strings.Contains(tool, ref.Hash) {
					t.Fatal("read CAS reference lost")
				}
			}
			// The original result and normal read API keep the complete payload.
			stdout, err := artifactOutput(store.root, *s.Actions[0].Result, "stdout")
			if err != nil || !strings.Contains(stdout, "EMBEDDED_THINKING_SENTINEL") {
				t.Fatal("summary modified the actual builtin receipt")
			}
		})
	}
}

func TestSemanticSummaryReadClassificationUsesCallAndShape(t *testing.T) {
	body, _ := json.Marshal(Message{ID: "source", Role: "assistant", Content: "visible", Thinking: "KEEP_ORDINARY_DATA"})
	raw, _ := json.Marshal(ToolResult{Stdout: string(body)})
	s := Snapshot{Messages: []Message{
		{ID: "source", Role: "assistant", Content: "visible", Thinking: "KEEP_ORDINARY_DATA"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "same", Name: "session_read", Arguments: `{"message_id":"source"}`}}},
		{Role: "tool", ToolCallID: "same", Content: string(raw)},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "same", Name: "read", Arguments: `{"path":"data"}`}}},
		{Role: "tool", ToolCallID: "same", Content: string(raw)},
		{Role: "user", Content: "next"},
	}}
	view, cut := summaryInput(&s, "", 3, []int{5}, 5, 16000)
	if cut != 5 || !strings.Contains(view[1].Content, "KEEP_ORDINARY_DATA") {
		t.Fatal("a reused call ID scrubbed arbitrary tool data")
	}
	read := s.Messages[0]
	read.ID = "different-source"
	if !strings.Contains(summaryMessage(s.Messages[2], nil, &read), "KEEP_ORDINARY_DATA") {
		t.Fatal("mismatched returned Message was rewritten")
	}
}

func TestSemanticSummaryResultSharedBudgetAndDeepFacts(t *testing.T) {
	wide := map[string]any{"status": "failed", "evidence_id": "wide-evidence"}
	for i := 0; i < 300; i++ {
		wide[fmt.Sprintf("value-%04d", i)] = strings.Repeat("body", 6)
	}
	wideJSON, _ := json.Marshal(wide)
	if len(wideJSON) < 10000 || len(wideJSON) >= artifactThreshold {
		t.Fatal("fixture too small")
	}
	deep := map[string]any{"a": strings.Repeat("large", 900), "middle": map[string]any{"business_state": "failed", "evidence_id": "deep-evidence", "details": map[string]any{"code": "REMOTE_EXIT_9", "outcome_uncertain": true}}, "z": strings.Repeat("large", 900)}
	for i := 0; i < 12; i++ {
		deep = map[string]any{"wrapper": deep}
	}
	for _, tc := range []struct {
		name   string
		result ToolResult
		facts  []string
	}{
		{"wide", ToolResult{Stdout: string(wideJSON), ExitCode: 1}, []string{"wide-evidence", `"status":"failed"`}},
		{"deep", ToolResult{MCPResult: mustSummaryJSON(t, map[string]any{"content": []any{map[string]any{"type": "text", "text": strings.Repeat("body", 1000)}}, "isError": true, "structuredContent": deep}), MCPIsError: true}, []string{"deep-evidence", "REMOTE_EXIT_9", `"outcome_uncertain":true`, `"business_state":"failed"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.result)
			view := summaryToolText(string(raw), nil, nil)
			for _, fact := range tc.facts {
				if !strings.Contains(view, fact) {
					t.Errorf("lost %s", fact)
				}
			}
			if len(view) > summaryToolBodyBytes+1000 || !utf8.ValidString(view) {
				t.Fatalf("disposable body did not share a budget: %d", len(view))
			}
			s := Snapshot{Prompt: "sys", Run: Run{ID: "budget", Context: ContextConfig{WindowTokens: 6500, OutputReserve: 500, KeepRecentTokens: 100}}, Messages: []Message{{Role: "user", Content: "exact constraints"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "closed", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "closed", Content: string(raw)}, {Role: "user", Content: "next"}}}
			_, _, _, err := projectSemanticContextMode(&s, nil, "", true)
			var plan *summaryNeeded
			if !errors.As(err, &plan) || len(plan.record.SourceMessageIDs) != 3 || EstimateContextTokens(plan.messages, nil) > 6000 {
				t.Fatalf("wide/deep group cannot advance intact: %v", err)
			}
		})
	}
}

func TestSemanticSummaryBusinessRowsShareBodyBudget(t *testing.T) {
	for _, field := range []string{"name", "source_code", "business_code"} {
		t.Run(field, func(t *testing.T) {
			rows := make([]any, 30)
			for i := range rows {
				rows[i] = map[string]any{field: strings.Repeat("business_body_", 23), "line": i}
			}
			stdout := mustSummaryJSON(t, map[string]any{"rows": rows, "status": "failed", "evidence_id": "rows-evidence", "diagnostic": map[string]any{"code": "REMOTE_EXIT_9"}})
			raw := mustSummaryJSON(t, ToolResult{Stdout: string(stdout), ExitCode: 1})
			if len(raw) < 9000 || len(raw) >= artifactThreshold {
				t.Fatalf("business fixture must remain inline: %d", len(raw))
			}
			if summaryResultFact(field, "SHORT_TOKEN") {
				t.Fatal("business field received an unbounded state/reference exemption")
			}
			view := summaryToolText(string(raw), nil, nil)
			for _, fact := range []string{`"status":"failed"`, "rows-evidence", "REMOTE_EXIT_9", `"exit_code":1`} {
				if !strings.Contains(view, fact) {
					t.Fatalf("known status/reference lost: %s", fact)
				}
			}
			if len(view) > summaryToolBodyBytes+1000 {
				t.Fatalf("business body escaped shared budget: %d", len(view))
			}
			s := Snapshot{Prompt: "sys", Run: Run{ID: "rows", Context: ContextConfig{WindowTokens: 6500, OutputReserve: 500, KeepRecentTokens: 100}}, Messages: []Message{
				{ID: "goal", Role: "user", Content: "preserve the exact request"},
				{ID: "call", ParentID: "goal", Role: "assistant", ToolCalls: []ToolCall{{ID: "rows-call", Name: "read", Arguments: "{}"}}},
				{ID: "result", ParentID: "call", Role: "tool", ToolCallID: "rows-call", Content: string(raw)},
				{ID: "next", ParentID: "result", Role: "user", Content: "next"},
			}}
			original := string(mustSummaryJSON(t, s.Messages))
			_, _, _, err := projectSemanticContextMode(&s, nil, "", true)
			var plan *summaryNeeded
			if !errors.As(err, &plan) || strings.Join(plan.record.SourceMessageIDs, ",") != "goal,call,result" || EstimateContextTokens(plan.messages, nil) > 6000 {
				t.Fatalf("business rows block the complete call/result group: %v", err)
			}
			if !strings.Contains(plan.messages[1].Content, "[call rows-call read]") {
				t.Fatal("summary omitted the tool call")
			}
			if !strings.Contains(plan.messages[1].Content, "tool_call_id=rows-call") {
				t.Fatal("summary omitted the tool result call ID")
			}
			if original != string(mustSummaryJSON(t, s.Messages)) {
				t.Fatal("summary changed original messages or business content")
			}
		})
	}
}

func TestSemanticSummaryBusinessLinesShareBodyBudget(t *testing.T) {
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("%04d", i) + strings.Repeat("x", 44)
	}
	result := ToolResult{Stdout: string(mustSummaryJSON(t, map[string]any{"lines": lines, "status": "failed", "evidence_id": "lines-evidence"})), ExitCode: 1}
	a, _ := newTestAgent(t, successProvider{})
	if err := a.archiveOutput(&result); err != nil {
		t.Fatal(err)
	}
	if result.Stdout == "" || len(result.Artifacts) != 0 {
		t.Fatal("business lines fixture must stay inline under the CAS threshold")
	}
	if summaryResultFact("lines", lines[0]) || !summaryResultFact("lines", float64(200)) {
		t.Fatal("line count exemption accepted business text or lost numeric count")
	}
	for _, preview := range []bool{false, true} {
		budget := 0
		_, keep := summaryResultValue(map[string]any{"lines": float64(200)}, "", &budget, preview)
		if keep != preview {
			t.Fatal("only numeric line counts in preview metadata may bypass body exhaustion")
		}
	}
	budget := 0
	if _, keep := summaryResultValue([]any{float64(200), lines[0]}, "lines", &budget, true); keep {
		t.Fatal("line array inherited its enclosing scalar exemption")
	}
	raw := mustSummaryJSON(t, result)
	view := summaryToolText(string(raw), nil, nil)
	if len(view) > summaryToolBodyBytes+1000 || !strings.Contains(view, "lines-evidence") || !strings.Contains(view, `"status":"failed"`) {
		t.Fatal("business line array escaped its body budget or lost facts")
	}
	s := Snapshot{Prompt: "sys", Run: Run{ID: "lines", Context: ContextConfig{WindowTokens: 6500, OutputReserve: 500, KeepRecentTokens: 100}}, Messages: []Message{
		{ID: "goal", Role: "user", Content: "preserve exact constraints"},
		{ID: "call", ParentID: "goal", Role: "assistant", ToolCalls: []ToolCall{{ID: "lines-call", Name: "read", Arguments: "{}"}}},
		{ID: "result", ParentID: "call", Role: "tool", ToolCallID: "lines-call", Content: string(raw)},
		{ID: "next", ParentID: "result", Role: "user", Content: "next"},
	}}
	original := string(mustSummaryJSON(t, s.Messages))
	_, _, _, err := projectSemanticContextMode(&s, nil, "", true)
	var plan *summaryNeeded
	if !errors.As(err, &plan) || strings.Join(plan.record.SourceMessageIDs, ",") != "goal,call,result" || EstimateContextTokens(plan.messages, nil) > 6000 {
		t.Fatalf("business lines block the complete call/result group: %v", err)
	}
	if !strings.Contains(plan.messages[1].Content, "[call lines-call read]") || !strings.Contains(plan.messages[1].Content, "tool_call_id=lines-call") {
		t.Fatal("summary split the lines call/result group")
	}
	if original != string(mustSummaryJSON(t, s.Messages)) {
		t.Fatal("summary changed original line-array messages")
	}
}

func mustSummaryJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSemanticSummaryRealCASRetainsTailDiagnostic(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	const secret = "CAS_PREVIEW_SECRET"
	r := ToolResult{Stdout: strings.Repeat("stdout noise ", 5000), Stderr: strings.Repeat("stderr noise ", 5000) + secret + " final-error ECONNRESET", ExitCode: 1, OutcomeUncertain: true, EvidenceID: "cas-evidence"}
	if err := a.archiveOutput(&r); err != nil {
		t.Fatal(err)
	}
	if r.Stdout != "" || r.Stderr != "" || len(r.Artifacts) != 2 {
		t.Fatal("fixture did not archive real output")
	}
	raw := mustSummaryJSON(t, r)
	view := summaryToolText(string(raw), nil, contextRedactor([]string{secret}))
	if !strings.Contains(view, "ECONNRESET") || !strings.Contains(view, "[redacted]") || strings.Contains(view, secret) || len(view) > summaryToolBodyBytes+1600 {
		t.Fatalf("CAS tail/size lost: %s", view)
	}
	for _, ref := range r.Artifacts {
		if !strings.Contains(view, ref.Hash) || ref.Preview == nil || !strings.Contains(view, ref.Preview.Path) {
			t.Fatal("CAS source locator lost")
		}
	}
	if !strings.Contains(view, `"outcome_uncertain":true`) || !strings.Contains(view, `"exit_code":1`) || !strings.Contains(view, "cas-evidence") {
		t.Fatal("CAS state lost")
	}
	got, err := artifactOutput(store.root, r, "stderr")
	if err != nil || !strings.Contains(got, secret) {
		t.Fatal("summary changed archived output")
	}
}

func BenchmarkSemanticSummaryLargeInput(b *testing.B) {
	for _, size := range []int{64 << 10, 1 << 20} {
		for _, kind := range []string{"thinking", "wide-stdout", "deep-mcp"} {
			b.Run(fmt.Sprintf("%s/%d", kind, size), func(b *testing.B) {
				result := ToolResult{Stdout: "visible", ExitCode: 0}
				thinking := ""
				switch kind {
				case "thinking":
					thinking = strings.Repeat("t", size)
				case "wide-stdout":
					fields := map[string]any{"state": "failed", "evidence_id": "bench-evidence"}
					for i := 0; i < size/32; i++ {
						fields[fmt.Sprintf("v%06d", i)] = strings.Repeat("x", 20)
					}
					raw, _ := json.Marshal(fields)
					result.Stdout = string(raw)
				case "deep-mcp":
					var value any = map[string]any{"state": "failed", "evidence_id": "bench-evidence", "body": strings.Repeat("x", size)}
					for i := 0; i < 32; i++ {
						value = map[string]any{"structuredContent": value}
					}
					result.MCPResult, _ = json.Marshal(value)
				}
				raw, _ := json.Marshal(result)
				s := Snapshot{Messages: []Message{{ID: "u", Role: "user", Content: "original"}, {Role: "assistant", Thinking: thinking, ToolCalls: []ToolCall{{ID: "c", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "c", Content: string(raw)}, {Role: "user", Content: "next"}}}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					view, cut := summaryInput(&s, "", 0, []int{1, 3}, 3, 10000)
					if cut != 3 || EstimateContextTokens(view, nil) > 10000 {
						b.Fatal("large summary input escaped its wire budget")
					}
				}
			})
		}
	}
}
