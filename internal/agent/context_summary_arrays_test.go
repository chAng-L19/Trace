package agent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSemanticSummaryArrayElementsDoNotInheritScalarFacts(t *testing.T) {
	fields := []string{"status", "state", "kind", "role", "outcome", "code", "exit_code", "error_code", "status_code", "eof", "truncated", "ok", "worker_status", "worker_outcome_uncertain", "lines", "evidence_id", "hash"}
	for _, field := range fields {
		for _, scalar := range []string{`"SHORT_TOKEN"`, `12345`, `true`, `null`} {
			t.Run(field+"/"+scalar, func(t *testing.T) {
				var value any
				if err := decodeToolJSON([]byte(`{"`+field+`":[`+scalar+`,[`+scalar+`]]}`), &value); err != nil {
					t.Fatal(err)
				}
				budget := 0
				if _, keep := summaryResultValue(value, "", &budget, true); keep || budget != 0 {
					t.Fatal("business array inherited a scalar fact exemption")
				}
			})
		}
		for _, kind := range []string{"text", "number", "bool"} {
			t.Run(field+"/complete-group/"+kind, func(t *testing.T) {
				items := make([]any, 1600)
				for i := range items {
					if kind == "number" {
						items[i] = 12345
					} else {
						items[i] = true
					}
				}
				if kind == "text" {
					items = make([]any, 200)
					for i := range items {
						items[i] = strings.Repeat("x", 48)
					}
				}
				raw := mustSummaryJSON(t, ToolResult{Stdout: string(mustSummaryJSON(t, map[string]any{field: items, "source": map[string]any{"evidence_id": "array-source"}, "diagnostic": map[string]any{"status": "failed", "code": "REMOTE_EXIT_9"}})), ExitCode: 1, OutcomeUncertain: true})
				if len(raw) < 8000 || len(raw) >= artifactThreshold {
					t.Fatalf("array fixture must stay below CAS threshold: %d", len(raw))
				}
				view := summaryToolText(string(raw), nil, nil)
				if len(view) > summaryToolBodyBytes+1000 {
					t.Fatalf("business array escaped shared budget: %d", len(view))
				}
				for _, fact := range []string{"array-source", "REMOTE_EXIT_9", `"status":"failed"`, `"exit_code":1`, `"outcome_uncertain":true`} {
					if !strings.Contains(view, fact) {
						t.Fatalf("protocol scalar lost: %s", fact)
					}
				}
				s := Snapshot{Prompt: "sys", Run: Run{ID: "arrays", Context: ContextConfig{WindowTokens: 6500, OutputReserve: 500, KeepRecentTokens: 100}}, Messages: []Message{
					{ID: "goal", Role: "user", Content: "exact original request"},
					{ID: "call", ParentID: "goal", Role: "assistant", ToolCalls: []ToolCall{{ID: "array-call", Name: "read", Arguments: "{}"}}},
					{ID: "result", ParentID: "call", Role: "tool", ToolCallID: "array-call", Content: string(raw)},
					{ID: "next", ParentID: "result", Role: "user", Content: "next"},
				}}
				original := string(mustSummaryJSON(t, s.Messages))
				_, _, _, err := projectSemanticContextMode(&s, nil, "", true)
				var plan *summaryNeeded
				if !errors.As(err, &plan) || strings.Join(plan.record.SourceMessageIDs, ",") != "goal,call,result" || EstimateContextTokens(plan.messages, nil) > 6000 {
					t.Fatalf("business array prevents a complete group: %v", err)
				}
				if !strings.Contains(plan.messages[1].Content, "[call array-call read]") || !strings.Contains(plan.messages[1].Content, "tool_call_id=array-call") || original != string(mustSummaryJSON(t, s.Messages)) {
					t.Fatal("summary changed original messages or split the call/result group")
				}
			})
		}
	}
}

func TestSemanticSummaryFactMatchesProtocolScalarType(t *testing.T) {
	for _, tc := range []struct {
		key   string
		value any
		want  bool
	}{
		{"status", "failed", true}, {"state", "unknown", true}, {"kind", "stdout", true},
		{"code", json.Number("503"), true}, {"exit_code", json.Number("-1"), true},
		{"lines", json.Number("200"), true}, {"bytes", json.Number("4096"), true},
		{"worker_outcome_uncertain", true, true}, {"mcp_is_error", true, true},
		{"evidence_id", "known-evidence", true}, {"hash", "known-hash", true},
		{"status", true, false}, {"state", json.Number("123"), false}, {"kind", false, false},
		{"code", true, false}, {"lines", true, false}, {"lines", "200", false},
		{"offset", json.Number("-1"), false}, {"code", json.Number("1.5"), false},
		{"code", json.Number("999999999999999999999999999999999"), false},
		{"status", nil, false}, {"kind", []any{true}, false}, {"code", map[string]any{"x": true}, false},
	} {
		if got := summaryResultFact(tc.key, tc.value); got != tc.want {
			t.Errorf("fact(%s, %#v) = %v, want %v", tc.key, tc.value, got, tc.want)
		}
	}
	// Artifact reference collections retain their own typed reference fields;
	// a zero body budget does not erase them or pass through preview body.
	var value any
	if err := decodeToolJSON([]byte(`{"artifacts":[{"hash":"cas-ref","kind":"stdout","bytes":123,"preview":{"path":"archive/path","lines":200,"head":{"text":"ordinary body"}}}]}`), &value); err != nil {
		t.Fatal(err)
	}
	budget := 0
	view, keep := summaryResultValue(value, "", &budget, false)
	raw := string(mustSummaryJSON(t, view))
	if !keep || !strings.Contains(raw, "cas-ref") || !strings.Contains(raw, "archive/path") || !strings.Contains(raw, `"lines":200`) || strings.Contains(raw, "ordinary body") {
		t.Fatal("typed reference collection lost its locators or exempted preview body")
	}
}
