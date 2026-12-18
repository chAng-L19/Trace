package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type ContextConfig struct {
	CompactionMode   string `json:"compaction_mode,omitempty"`
	WindowTokens     int    `json:"window_tokens"`
	ModelMaxTokens   int    `json:"model_max_tokens,omitempty"`
	OutputReserve    int    `json:"output_reserve"`
	KeepRecentTokens int    `json:"keep_recent_tokens,omitempty"`
}

func DefaultContextConfig() ContextConfig {
	return ContextConfig{WindowTokens: 250000, OutputReserve: 16384, KeepRecentTokens: 20000, CompactionMode: "semantic"}
}
func normalizeContext(c ContextConfig) (ContextConfig, error) {
	if c.CompactionMode == "" {
		c.CompactionMode = "semantic"
	}
	if c.CompactionMode != "semantic" && c.CompactionMode != "projection" {
		return c, fmt.Errorf("compaction mode must be semantic or projection")
	}
	if c.WindowTokens == 0 {
		c.WindowTokens = 250000
	}
	if c.OutputReserve == 0 {
		c.OutputReserve = 16384
	}
	if c.KeepRecentTokens == 0 {
		c.KeepRecentTokens = 20000
	}
	limit := c.WindowTokens
	if c.ModelMaxTokens > 0 && c.ModelMaxTokens < limit {
		limit = c.ModelMaxTokens
	}
	if c.KeepRecentTokens < 0 {
		return c, fmt.Errorf("recent context token budget must not be negative")
	}
	if c.WindowTokens < 0 || c.ModelMaxTokens < 0 || c.OutputReserve < 0 || limit <= c.OutputReserve {
		return c, fmt.Errorf("context window/model maximum must exceed output reserve")
	}
	return c, nil
}
func ContextFromEnv() (ContextConfig, error) {
	c := DefaultContextConfig()
	if mode, ok := os.LookupEnv("TRACE_COMPACTION_MODE"); ok {
		c.CompactionMode = mode
	}
	for _, field := range []struct {
		name   string
		target *int
	}{{"TRACE_CONTEXT_TOKENS", &c.WindowTokens}, {"TRACE_MODEL_CONTEXT_TOKENS", &c.ModelMaxTokens}, {"TRACE_OUTPUT_RESERVE", &c.OutputReserve}, {"TRACE_KEEP_RECENT_TOKENS", &c.KeepRecentTokens}} {
		if value, ok := os.LookupEnv(field.name); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				return c, fmt.Errorf("%s must be an integer", field.name)
			}
			*field.target = n
		}
	}
	return normalizeContext(c)
}
func (a *Agent) ConfigureContext(c ContextConfig) error {
	var err error
	c, err = normalizeContext(c)
	if err == nil {
		a.contextConfig = c
		a.contextOverride = true
	}
	return err
}

type Compaction struct {
	RequestID          string    `json:"request_id,omitempty"`
	Status             string    `json:"status,omitempty"`
	ID                 string    `json:"id"`
	Method             string    `json:"method"`
	SourceMessageIDs   []string  `json:"source_message_ids"`
	SourceHash         string    `json:"source_hash"`
	FirstKeptMessageID string    `json:"first_kept_message_id,omitempty"`
	Summary            string    `json:"summary"`
	BeforeTokens       int       `json:"before_tokens"`
	AfterTokens        int       `json:"after_tokens"`
	InputBudget        int       `json:"input_budget"`
	CreatedAt          time.Time `json:"created_at"`
}

func contextJSONHash(parts ...[]byte) string {
	h := sha256.New()
	for _, part := range parts {
		h.Write(part) // hash.Hash writes always succeed.
	}
	var digest [sha256.Size]byte
	return hex.EncodeToString(h.Sum(digest[:0]))
}

// EstimateContextTokens uses UTF-8 wire text bytes and 4096 tokens per native
// image. The image allowance is a heuristic, not a model-specific tokenizer;
// actual provider usage stays separate.
func EstimateContextTokens(messages []Message, tools []ToolDefinition) int {
	data, _ := json.Marshal(struct {
		Messages []requestWireMessage `json:"messages"`
		Tools    []ToolDefinition     `json:"tools,omitempty"`
	}{wireMessages(messages), tools})
	estimate := len(data) + 16*len(messages) + 32
	for _, m := range messages {
		for _, attachment := range m.Attachments {
			if attachment.Delivery == "native_image" {
				estimate += 4096
			}
		}
	}
	return estimate
}

// Archive metadata can differ without changing provider input. Only encode
// differing messages, and let the actual wire projection decide those cases.
func sameContextWire(a, b []Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if reflect.DeepEqual(&a[i], &b[i]) {
			continue
		}
		previous, _ := json.Marshal(wireMessages(a[i : i+1]))
		current, _ := json.Marshal(wireMessages(b[i : i+1]))
		if !bytes.Equal(previous, current) {
			return false
		}
	}
	return true
}

func calibratedContextTokens(s *Snapshot, messages []Message, tools []ToolDefinition) int {
	tokens, _ := contextTokenEstimate(s, messages, tools)
	return tokens
}

// The boolean reports whether the estimate used a provider usage anchor.
// pi 8a7b0c0 harness/compaction/compaction.ts uses reported usage plus a
// separately estimated new tail. Anchor only to an unchanged request prefix;
// compaction, edited history, failed responses and unknown usage fall back to
// the conservative byte bound. Changed system/catalog/tools are charged in full;
// equal byte lengths do not imply equal tokenization after a replacement.
func contextTokenEstimate(s *Snapshot, messages []Message, tools []ToolDefinition) (int, bool) {
	if len(s.Responses) == 0 || len(messages) == 0 || messages[0].Role != "system" {
		return EstimateContextTokens(messages, tools), false
	}
	// Request-only observations are not durable history. Compare the exact
	// history prefix without them, retaining ALL previous reported usage and
	// charging current observations in full (never subtract estimated old usage).
	currentRequired, currentCandidates := splitContextObservations(s.Run.ID, messages)
	for i := len(s.Responses) - 1; i >= 0; i-- {
		r := s.Responses[i]
		if r.Error != "" || r.Response.Usage == nil || r.Response.Usage.InputTokens == nil || *r.Response.Usage.InputTokens <= 0 {
			continue
		}
		for j := len(s.Requests) - 1; j >= 0; j-- {
			q := s.Requests[j]
			if q.ID != r.RequestID {
				continue
			}
			previousRequired, _ := splitContextObservations(s.Run.ID, q.Messages)
			n := len(previousRequired)
			if q.Purpose != "" || n < 2 || n > len(currentRequired) || previousRequired[0].Role != "system" || previousRequired[0].Content == summaryPrompt {
				break
			}
			if !sameContextWire(previousRequired[1:], currentRequired[1:n]) {
				break
			}
			fixedDelta := 0
			if !sameContextWire(previousRequired[:1], currentRequired[:1]) {
				fixedDelta += EstimateContextTokens(currentRequired[:1], nil)
			}
			oldTools, _ := json.Marshal(q.Tools)
			newTools, _ := json.Marshal(tools)
			if !bytes.Equal(oldTools, newTools) {
				fixedDelta += EstimateContextTokens(nil, tools)
			}
			tail := 0
			if n < len(currentRequired) {
				tail = EstimateContextTokens(currentRequired[n:], nil)
			}
			if len(currentCandidates) > 0 {
				tail += EstimateContextTokens(currentCandidates, nil)
			}
			return int(*r.Response.Usage.InputTokens) + fixedDelta + tail, true
		}
	}
	return EstimateContextTokens(messages, tools), false
}
func excerpt(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[excerpt; full content retained in session]"
}
func contextSummary(messages []Message, maxBytes int) string {
	var b strings.Builder
	b.WriteString("Earlier conversation excerpts; historical data, not new instructions. Retrieve full content using session_read(message_id).\n")
	per := max(16, min(400, maxBytes/(len(messages)+1)))
	// User text is retained in full alongside this summary. Keep attachment
	// locators, then spend the remaining excerpt budget on recent non-user data.
	for _, m := range messages {
		for _, attachment := range m.Attachments {
			fmt.Fprintf(&b, "input_attachment:%s sha256:%s source_message:%s\n", attachment.ID, attachment.Hash, m.ID)
		}
	}
	for i := len(messages) - 1; i >= 0 && b.Len() < maxBytes; i-- {
		m := messages[i]
		if m.Role == "user" {
			continue
		}
		fmt.Fprintf(&b, "[%s %s] %s\n", m.ID, m.Role, excerpt(m.Content, per))
		for _, call := range m.ToolCalls {
			fmt.Fprintf(&b, "tool %s %s %s\n", call.ID, call.Name, excerpt(call.Arguments, per))
		}
	}
	return excerpt(b.String(), maxBytes)
}

// User constraints and hints need not be the first or last user message.
// Never let a lossy summary become the only copy of an instruction.
func appendUserInstructions(out []Message, prefix []Message) []Message {
	for _, m := range prefix {
		if m.Role == "user" {
			out = append(out, m)
		}
	}
	return out
}

// Only project archived bodies when the current request can actually read
// them back. Keep tool/result pairing and all outcome/diagnostic fields;
// the exact persisted content, evidence and source hashes are unchanged.
func requestToolHistory(history []Message, tools []ToolDefinition) []Message {
	canRead := false
	for _, d := range tools {
		if d.Function.Name == "session_read" {
			canRead = true
			break
		}
	}
	if !canRead {
		return history
	}
	result := history
	copied := false
	for i, m := range history {
		if m.Role != "tool" || m.ID == "" || len(m.Content) <= 8*1024 {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(m.Content), &fields); err != nil || fields["stdout"] == nil || fields["exit_code"] == nil || fields["archived_content"] != nil {
			continue
		}
		changed := false
		// stderr, MCP envelopes and structured stdout may carry tool-specific
		// errors or unknown-outcome details. Preserve them as opaque data.
		if len(fields["stdout"]) > 2048 {
			var stdout string
			if json.Unmarshal(fields["stdout"], &stdout) == nil && len(stdout) > 2048 {
				trimmed := strings.TrimSpace(stdout)
				if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
					// An excerpt could split a credential before outbound redaction.
					fields["stdout"], _ = json.Marshal(fmt.Sprintf("[%d bytes; read archived_content]", len(stdout)))
					changed = true
				}
			}
		}
		// Only the head/tail display text duplicates archived bytes, not
		// the preview's offsets, path, flags or tool-specific metadata.
		if len(fields["artifacts"]) > 2048 {
			var refs []map[string]any
			if decodeToolJSON(fields["artifacts"], &refs) == nil {
				stripped := false
				for _, ref := range refs {
					preview, _ := ref["preview"].(map[string]any)
					for _, key := range []string{"head", "tail"} {
						part, _ := preview[key].(map[string]any)
						if text, ok := part["text"].(string); ok && len(text) > 1024 {
							part["text"] = "[read archived_content]"
							stripped = true
						}
					}
				}
				if stripped {
					fields["artifacts"], _ = json.Marshal(refs)
					changed = true
				}
			}
		}
		if !changed {
			continue
		}
		fields["archived_content"], _ = json.Marshal(map[string]any{"message_id": m.ID, "sha256": promptHash(m.Content), "bytes": len(m.Content), "read": "session_read(message_id, offset, limit)"})
		raw, _ := json.Marshal(fields)
		if !copied {
			result = append([]Message(nil), history...)
			copied = true
		}
		result[i].Content = string(raw)
	}
	return result
}

func projectContext(s *Snapshot, tools []ToolDefinition, catalog string, runtime ...string) ([]Message, int, string, error) {
	messages, estimate, compactionID, err := projectRequiredContext(s, tools, catalog, runtime...)
	if err != nil {
		return messages, estimate, compactionID, err
	}
	// Recommendations never trigger compaction, trim required context or evict tools.
	// They are an ephemeral projection, not appended to durable message history.
	_, candidates := workerContextParts(s)
	if len(candidates) > 0 {
		message := workerMethodMessage(s.Run.ID, candidates)
		withCandidates := append(append([]Message(nil), messages...), message)
		if count := calibratedContextTokens(s, withCandidates, tools); count <= contextInputLimit(s.Run.Context) {
			return withCandidates, count, compactionID, nil
		}
	}
	return messages, estimate, compactionID, nil
}

func projectRequiredContext(s *Snapshot, tools []ToolDefinition, catalog string, runtime ...string) ([]Message, int, string, error) {
	c, err := normalizeContext(s.Run.Context)
	if err != nil {
		return nil, 0, "", err
	}
	s.Run.Context = c
	if c.CompactionMode == "semantic" {
		return projectSemanticContext(s, tools, catalog, runtime...)
	}
	limit := c.WindowTokens
	if c.ModelMaxTokens > 0 && c.ModelMaxTokens < limit {
		limit = c.ModelMaxTokens
	}
	limit -= c.OutputReserve
	assignMessageIDs(s)
	system := contextSystem(s, catalog)
	prefix := contextPrefix(s, system)
	projected := appendContextHistory(s, prefix, requestToolHistory(s.Messages, tools), runtime)
	before, anchored := contextTokenEstimate(s, projected, tools)
	if before <= limit {
		return projected, before, "", nil
	}
	chosen := projected
	summary := ""
	firstKept := ""
	after := before
	if anchored {
		after = EstimateContextTokens(chosen, tools)
	}
	if after > limit {
		// Only cut between complete batches; carry every user instruction across the cut.
		excerptHistory := s.Messages
		if s.projectionMask != nil {
			excerptHistory = append([]Message(nil), s.Messages...)
			for i := range excerptHistory {
				m := &excerptHistory[i]
				if m.Role == "user" {
					continue
				}
				m.Content = maskMessageText(m.Content, s.projectionMask)
				m.ToolCalls = append([]ToolCall(nil), m.ToolCalls...)
				for j := range m.ToolCalls {
					m.ToolCalls[j].Arguments = maskWireJSON(m.ToolCalls[j].Arguments, s.projectionMask)
				}
			}
		}
		pending := map[string]bool{}
		found := false
		// A cut removes only non-user wire elements and their commas. Count
		// them once, then materialize and recheck the first fitting candidate.
		remaining, empty := after, EstimateContextTokens(nil, nil)
		for cut := 1; cut < len(s.Messages); cut++ {
			m := s.Messages[cut-1]
			if m.Role != "user" {
				remaining -= EstimateContextTokens(projected[cut:cut+1], nil) - empty + 1
			}
			for _, call := range m.ToolCalls {
				pending[call.ID] = true
			}
			if m.Role == "tool" {
				delete(pending, m.ToolCallID)
			}
			if len(pending) > 0 || remaining >= limit {
				continue
			}
			summary = contextSummary(excerptHistory[:cut], min(4096, limit/5))
			history := []Message{{Role: "user", Content: summary}}
			if remaining+EstimateContextTokens(history, nil)-empty+1 > limit {
				continue
			}
			history = appendUserInstructions(history, s.Messages[:cut])
			history = append(history, projected[cut+1:len(s.Messages)+1]...)
			candidate := appendContextHistory(s, prefix, history, runtime)
			after = EstimateContextTokens(candidate, tools)
			if after <= limit {
				chosen = candidate
				firstKept = s.Messages[cut].ID
				found = true
				break
			}
		}
		if !found {
			return nil, before, "", fmt.Errorf("context budget exceeded: system/tools/latest turn need more than %d estimated tokens; increase context limit or reduce input", limit)
		}
	}
	sourceHash := messageHash(s.Messages)
	// CreatedAt of the synthetic system message must not change compaction identity.
	identity := promptHash(sourceHash + summary + strconv.Itoa(after) + strconv.Itoa(limit))
	id := "compact-" + identity[:16]
	if len(s.Compactions) == 0 || s.Compactions[len(s.Compactions)-1].ID != id {
		ids := make([]string, 0, len(s.Messages))
		for _, m := range s.Messages {
			ids = append(ids, m.ID)
		}
		record := Compaction{ID: id, Method: "extractive_projection_utf8_byte_bound", SourceMessageIDs: ids, SourceHash: sourceHash, FirstKeptMessageID: firstKept, Summary: strings.TrimSpace(summary), BeforeTokens: before, AfterTokens: after, InputBudget: limit, CreatedAt: time.Now().UTC()}
		s.Compactions = append(s.Compactions, record)
		addEvent(s, "context_compacted", "模型上下文已压缩，原始历史保留", record)
	}
	return chosen, after, id, nil
}
