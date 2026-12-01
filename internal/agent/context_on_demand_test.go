package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestOnDemandHistoryPairsHashesAndExactPages(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	raw, _ := json.Marshal(ToolResult{Stdout: strings.Repeat("原始观察", 1000), OutcomeUncertain: true, ExitCode: -1, EvidenceID: "ev-original"})
	s, err := store.Update(id, func(s *Snapshot) error {
		s.Messages = []Message{{Role: "user", Content: "keep my constraints"}, {Role: "assistant", ToolCalls: []ToolCall{{ID: "call", Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: "call", Content: string(raw)}}
		assignMessageIDs(s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	original := messageHash(s.Messages)
	m := s.Messages[2]
	reader, _ := a.registry.Lookup("session_read")
	for _, mode := range []string{"projection", "semantic"} {
		s.Run.Context.CompactionMode = mode
		if s.Run.Context.WindowTokens == 0 {
			s.Run.Context = DefaultContextConfig()
			s.Run.Context.CompactionMode = mode
		}
		q, _, _, err := projectContext(&s, []ToolDefinition{reader.Definition}, "")
		if err != nil || len(q) < 4 || len(q[2].ToolCalls) != 1 {
			t.Fatalf("missing pair: %v", err)
		}
		got := q[3]
		if got.ID != m.ID || got.ToolCallID != "call" || q[2].ToolCalls[0].ID != got.ToolCallID || len(got.Content) >= len(raw)/2 || !strings.Contains(got.Content, `"outcome_uncertain":true`) || !strings.Contains(got.Content, "ev-original") || !strings.Contains(got.Content, promptHash(m.Content)) {
			t.Fatalf("%s lost receipt identity/state", mode)
		}
		if messageHash(s.Messages) != original {
			t.Fatal("source history changed")
		}
		q, _, _, err = projectContext(&s, nil, "")
		if err != nil || len(q) < 4 || q[3].Content != m.Content {
			t.Fatalf("%s cut a body with no read tool: %v", mode, err)
		}
	}
	assertPages := func(view string, redacted bool) {
		t.Helper()
		const limit = 997
		for offset := 0; offset < len(view); offset += limit {
			args, err := json.Marshal(map[string]any{"message_id": m.ID, "offset": offset, "limit": limit})
			if err != nil {
				t.Fatal(err)
			}
			v, err := a.builtin(context.Background(), id, ToolCall{Name: "session_read", Arguments: string(args)})
			if err != nil {
				t.Fatal(err)
			}
			page := v.(map[string]any)
			end := min(offset+limit, len(view))
			if page["redacted"] != redacted || page["sha256"] != promptHash(view) || page["source_sha256"] != promptHash(m.Content) {
				t.Fatalf("wrong view or source identity at offset %d (redacted=%t)", offset, redacted)
			}
			if page["message_id"] != m.ID || page["bytes"] != len(view) || page["offset"] != offset || page["next_offset"] != end || page["eof"] != (end == len(view)) {
				t.Fatalf("wrong page bounds at offset %d (redacted=%t)", offset, redacted)
			}
			block, err := base64.StdEncoding.DecodeString(page["data_base64"].(string))
			if err != nil || string(block) != view[offset:end] {
				t.Fatalf("page bytes differ at offset %d (redacted=%t)", offset, redacted)
			}
		}
	}
	assertPages(m.Content, false)
	t.Setenv("TRACE_TASK_SECRET_ENVS", "TRACE_TEST_PAGE_SECRET")
	t.Setenv("TRACE_TEST_PAGE_SECRET", "原始观察")
	plain, err := a.builtin(context.Background(), id, ToolCall{Name: "session_read", Arguments: fmt.Sprintf(`{"message_id":%q}`, m.ID)})
	if err != nil {
		t.Fatal(err)
	}
	legacy := plain.(Message)
	// JSON object order is not the redaction contract. Verify every key/value
	// independently of the implementation, then verify the exact bytes it serves.
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal([]byte(legacy.Content), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(m.Content, "原始观察", "[redacted]")), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || strings.Contains(legacy.Content, "原始观察") {
		t.Fatal("masked view leaked a secret or changed another receipt field")
	}
	assertPages(legacy.Content, true)
	saved, err := a.ReadMessage(id, m.ID)
	if err != nil || legacy.ID != m.ID || saved.Content != m.Content {
		t.Fatal("legacy read lost its identity or changed stored bytes")
	}
}

func TestOnDemandContractGoalAndMiddleInstruction(t *testing.T) {
	for _, mode := range []string{"semantic", "projection"} {
		s := Snapshot{Run: Run{ID: "r", Goal: "original goal", Context: ContextConfig{WindowTokens: 10000, OutputReserve: 500, CompactionMode: mode}}, RootContract: &RootContract{Version: 2, Goal: "original goal", CompletionCriteria: "preserve exact acceptance"}, Messages: []Message{{Role: "user", Content: "original goal"}, {Role: "user", Content: "the only hint and unique restriction"}, {Role: "assistant", Content: strings.Repeat("old ", 3500)}, {Role: "user", Content: "follow-up"}}}
		assignMessageIDs(&s)
		if mode == "semantic" {
			s.Compactions = []Compaction{{ID: "summary", Method: "llm_semantic", Status: "completed", Summary: "historical reply", SourceMessageIDs: []string{s.Messages[0].ID, s.Messages[1].ID, s.Messages[2].ID}, SourceHash: messageHash(s.Messages[:3])}}
		}
		raw := valueHash(s.RootContract)
		runtime := verificationContext(&s)
		if strings.Contains(runtime, "original goal") || !strings.Contains(runtime, "preserve exact acceptance") {
			t.Fatal("goal repeated or exact condition missing")
		}
		q, _, _, err := projectContext(&s, nil, "", runtime)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []int{0, 1, 3} {
			found := false
			for _, m := range q {
				if m.ID == s.Messages[want].ID && m.Content == s.Messages[want].Content {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s lost instruction %d", mode, want)
			}
		}
		if raw != valueHash(s.RootContract) {
			t.Fatal("persisted contract changed")
		}
		s.Messages[0].Content = "different worker objective"
		if !strings.Contains(verificationContext(&s), "original goal") {
			t.Fatal("lost sole contract goal")
		}
	}
}

func TestOnDemandChainIndexAndScopedStalePin(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	s, err := store.Update(id, func(s *Snapshot) error {
		for i := 0; i < 18; i++ {
			name := fmt.Sprintf("history-%02d", i)
			s.EvidenceChainRefs = append(s.EvidenceChainRefs, EvidenceChainReference{SourceRunID: "absent", ChainID: name, ChainHash: "pin-" + name, Purpose: "original purpose"})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := chainContext(&Snapshot{EvidenceChains: []EvidenceChain{{MethodID: "auto-frozen", ID: "historical"}}}); got != "" {
		t.Fatal("automatic-only archive became a required message")
	}
	before := valueHash(s.EvidenceChainRefs)
	brief := chainContext(&s)
	if strings.Contains(brief, "history-00") || !strings.Contains(brief, "history-17") || !strings.Contains(brief, `"ref_count":18`) || before != valueHash(s.EvidenceChainRefs) {
		t.Fatal("unbounded/mutating chain index")
	}
	v, err := a.evidenceChainBuiltin(id, ToolCall{Name: "evidence_chain_search", Arguments: `{"scoped":true,"query":"original purpose","limit":1}`})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"verification":"invalid"`) || !strings.Contains(string(raw), `"chain_hash":"pin-`) || !strings.Contains(string(raw), `"next_before":`) || strings.Contains(string(raw), `"operations":`) {
		t.Fatalf("missing/changed pin not reported: %s", raw)
	}
}

func TestOnDemandProjectionPreservesOpaqueDiagnostics(t *testing.T) {
	reader, _ := NewToolRegistry().Lookup("session_read")
	stderr := strings.Repeat("detail ", 550) + "important final diagnostic"
	mcp := map[string]any{"isError": true, "content": []string{stderr}, "vendor_state": map[string]any{"unknown": true, "code": "worker_uncertain"}}
	for _, stdout := range []string{strings.Repeat("ordinary text ", 800), `{"tool_error":"` + stderr + `"}`} {
		body := map[string]any{"stdout": stdout, "stderr": stderr, "exit_code": -1, "error": "tool error", "outcome_uncertain": true, "mcp_result": mcp, "worker_cleanup_error": "pending"}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		original := []Message{{Role: "tool", ID: "receipt", ToolCallID: "pair", Content: string(raw)}}
		got := requestToolHistory(original, []ToolDefinition{reader.Definition})[0]
		if got.ToolCallID != "pair" || original[0].Content != string(raw) {
			t.Fatal("changed stored receipt or pairing")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(got.Content), &fields); err != nil {
			t.Fatal(err)
		}
		for key, value := range body {
			if key == "stdout" && !strings.HasPrefix(stdout, "{") {
				continue
			}
			want, err := json.Marshal(value)
			if err != nil || string(fields[key]) != string(want) {
				t.Fatalf("lost %s", key)
			}
		}
	}
}
