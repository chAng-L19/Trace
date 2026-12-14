package agent

import (
	"strings"
	"testing"
)

type countedContextSchema struct{ encodes int }

func (s *countedContextSchema) MarshalJSON() ([]byte, error) {
	s.encodes++
	return []byte(`{"type":"object"}`), nil
}

func TestUsageCalibrationOnlyEncodesFallbackWhenNeeded(t *testing.T) {
	for _, name := range []string{"anchored", "native-image-tail", "tools-changed", "empty", "non-system", "missing-usage", "nil-input", "zero-usage", "failed-response", "edited-prefix", "summary", "purpose"} {
		t.Run(name, func(t *testing.T) {
			schema := &countedContextSchema{}
			tools := []ToolDefinition{{}}
			tools[0].Function.Name = "fixture"
			tools[0].Function.Parameters = schema
			prior := []Message{{Role: "system", Content: "system"}, {Role: "user", Content: "objective"}}
			input := int64(500)
			s := Snapshot{Requests: []ModelRequest{{ID: "request", Messages: prior, Tools: tools}}, Responses: []ResponseRecord{{RequestID: "request", Response: ModelResponse{Usage: &TokenUsage{InputTokens: &input}}}}}
			current := append(append([]Message(nil), prior...), Message{Role: "assistant", Content: "tail"})
			switch name {
			case "empty":
				current = nil
			case "non-system":
				current[0].Role = "user"
			case "missing-usage":
				s.Responses[0].Response.Usage = nil
			case "nil-input":
				s.Responses[0].Response.Usage.InputTokens = nil
			case "zero-usage":
				input = 0
			case "failed-response":
				s.Responses[0].Error = "failed"
			case "edited-prefix":
				current[1].Content = "changed"
			case "summary":
				s.Requests[0].Messages = append([]Message(nil), prior...)
				s.Requests[0].Messages[0].Content = summaryPrompt
			case "purpose":
				s.Requests[0].Purpose = "summary"
			case "native-image-tail":
				current[2].Attachments = []InputAttachment{{Delivery: "native_image"}}
			case "tools-changed":
				tools = append([]ToolDefinition(nil), tools...)
				tools[0].Function.Description = "updated"
			}
			want := EstimateContextTokens(current, tools)
			wantEncodes := 1
			if name == "anchored" || name == "native-image-tail" || name == "tools-changed" {
				want = int(input) + EstimateContextTokens(current[2:], nil)
				wantEncodes = 2 // Existing old/new schema comparison only; no full fallback.
				if name == "tools-changed" {
					want += EstimateContextTokens(nil, tools)
					wantEncodes++
				}
			}
			schema.encodes = 0
			if got := calibratedContextTokens(&s, current, tools); got != want {
				t.Fatalf("estimate=%d want=%d", got, want)
			}
			if schema.encodes != wantEncodes {
				t.Fatalf("schema encodes=%d want=%d", schema.encodes, wantEncodes)
			}
		})
	}
}

func TestUsageCalibrationInterleavedWireIdentity(t *testing.T) {
	prior := []Message{
		{Role: "system", Content: "system"},
		{Role: "user", ID: "r-worker-context", Content: "old observation"},
		{Role: "user", ID: "original", Attachments: []InputAttachment{{Delivery: "native_image", Hash: "image"}}},
		{Role: "assistant", Thinking: "reason", ToolCalls: []ToolCall{{ID: "c", Name: "read", Arguments: `{ "n":9007199254740993}`}}},
		{Role: "tool", ToolCallID: "c", Content: "result"},
	}
	input := int64(77)
	s := Snapshot{Run: Run{ID: "r"}, Requests: []ModelRequest{{ID: "q", Messages: prior}}, Responses: []ResponseRecord{{RequestID: "q", Response: ModelResponse{Usage: &TokenUsage{InputTokens: &input}}}}}
	original := messageHash(prior)
	for _, edit := range []string{"metadata", "image", "thinking", "arguments", "pair"} {
		t.Run(edit, func(t *testing.T) {
			current := []Message{prior[0], prior[2], prior[3], prior[4], {Role: "user", Content: "next"}, {Role: "user", ID: "r-runtime-observations", Content: "current budget"}}
			current[1].ID = "new-id"
			switch edit {
			case "image":
				current[1].Attachments = []InputAttachment{prior[2].Attachments[0]}
				current[1].Attachments[0].dataURL = "data:image/png;base64,AAAA"
			case "thinking":
				current[2].Thinking = "edited"
			case "arguments":
				current[2].ToolCalls = []ToolCall{prior[3].ToolCalls[0]}
				current[2].ToolCalls[0].Arguments = `{"n": 9007199254740993}`
			case "pair":
				current[3].ToolCallID = "d"
			}
			want := EstimateContextTokens(current, nil)
			if edit == "metadata" {
				want = int(input) + EstimateContextTokens(current[4:5], nil) + EstimateContextTokens(current[5:], nil)
			}
			if got := calibratedContextTokens(&s, current, nil); got != want || messageHash(prior) != original {
				t.Fatalf("estimate=%d want=%d or prior request mutated", got, want)
			}
		})
	}
}

func TestContextProjectionClosedCutWireBudget(t *testing.T) {
	schema := &countedContextSchema{}
	tools := []ToolDefinition{{Type: "function"}}
	tools[0].Function.Name, tools[0].Function.Parameters = "session_read", schema
	s := Snapshot{Run: Run{ID: "cut"}, Prompt: strings.Repeat("p", 21000), Messages: []Message{
		{Role: "user", Content: "goal", Attachments: []InputAttachment{{Delivery: "native_image", Hash: "img"}}},
		{Role: "assistant", Thinking: strings.Repeat("x", 30000), ToolCalls: []ToolCall{{ID: "one", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "one", Content: `{"exit_code":0,"stdout":"` + strings.Repeat("x", 10000) + `"}`},
		{Role: "user", Content: "middle constraint"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "two", Name: "read", Arguments: `{"k":"<&>"}`}}},
		{Role: "tool", ToolCallID: "two", Content: strings.Repeat("<&>中\n", 300)},
		{Role: "user", Content: "latest"},
	}}
	assignMessageIDs(&s)
	runtime := []string{"current budget"}
	// Both limits are above the point where the excerpt budget reaches 4096.
	history := []Message{{Role: "user", Content: contextSummary(s.Messages[:3], 4096)}, s.Messages[0]}
	want := appendContextHistory(&s, contextPrefix(&s, contextSystem(&s, "")), append(history, s.Messages[3:]...), runtime)
	exact := EstimateContextTokens(want, tools)
	for _, tc := range []struct{ limit, cut int }{{exact, 3}, {exact - 1, 6}} {
		s.Run.Context = ContextConfig{CompactionMode: "projection", WindowTokens: tc.limit + 500, OutputReserve: 500}
		schema.encodes = 0
		messages, n, _, err := projectContext(&s, tools, "", runtime...)
		if err != nil || len(s.Compactions) == 0 || s.Compactions[len(s.Compactions)-1].FirstKeptMessageID != s.Messages[tc.cut].ID {
			t.Fatalf("limit=%d expected cut=%d: %v", tc.limit, tc.cut, err)
		}
		if schema.encodes > 2 {
			t.Fatalf("encoded schema %d times, want at most initial and final wire checks", schema.encodes)
		}
		if n != EstimateContextTokens(messages, tools) || n > tc.limit || tc.cut == 3 && n != exact {
			t.Fatalf("cut=%d estimate=%d limit=%d", tc.cut, n, tc.limit)
		}
	}
}

func BenchmarkContextProjectionCuts(b *testing.B) {
	schema := &countedContextSchema{}
	tools := []ToolDefinition{{Type: "function"}}
	tools[0].Function.Name, tools[0].Function.Parameters = "read", schema
	s := Snapshot{Run: Run{ID: "cuts", Context: ContextConfig{CompactionMode: "projection", WindowTokens: 9000, OutputReserve: 500}}, Prompt: "system"}
	s.Messages = []Message{{Role: "user", Content: "goal"}}
	for i := 0; i < 128; i++ {
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: strings.Repeat("x", 1024)})
	}
	assignMessageIDs(&s)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, id, err := projectContext(&s, tools, ""); err != nil || id == "" {
			b.Fatalf("projection: id=%q err=%v", id, err)
		}
	}
	b.ReportMetric(float64(schema.encodes)/float64(b.N), "schema-encodes/op")
}
