package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"trace/internal/agent"
)

// Keep host execution capabilities, not ambient product configuration. In
// particular a copied binary still needs the externally provisioned exec root.
func standaloneRuntimeEnv(name string) bool {
	switch strings.ToUpper(name) {
	case "TRACE_EXEC_CGROUP_ROOT", "TRACE_EXEC_RESOURCE_MODE",
		"TRACE_EXEC_MEMORY_BYTES", "TRACE_EXEC_PIDS", "TRACE_EXEC_OUTPUT_BYTES":
		return true
	}
	return false
}

func standaloneEnv(environ []string) []string {
	var env []string
	for _, value := range environ {
		name := strings.SplitN(value, "=", 2)[0]
		if !strings.HasPrefix(strings.ToUpper(name), "TRACE_") || standaloneRuntimeEnv(name) {
			env = append(env, value)
		}
	}
	return env
}

// Runtime context and audit continuations can follow a tool observation. Route
// these fixed fixtures by their call identity, never by the last message role.
func standaloneToolObserved(messages []agent.Message, callID string) bool {
	for _, message := range messages {
		if message.Role == "tool" && message.ToolCallID == callID {
			return true
		}
	}
	return false
}

func checkStandaloneUnavailable(t *testing.T, raw []byte, callID string) {
	t.Helper()
	var s agent.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Run.Status != agent.StatusCompleted || len(s.Actions) != 0 || len(s.Evidence) != 1 {
		t.Fatalf("unregistered tool: status=%s actions=%d evidence=%d", s.Run.Status, len(s.Actions), len(s.Evidence))
	}
	e := s.Evidence[0]
	var result agent.ToolResult
	if e.CallID != callID || e.Type != "runtime_observation" || e.Verification != "unverified" ||
		json.Unmarshal([]byte(e.Content), &result) != nil || result.WorkerStatus != "not_started" {
		t.Fatalf("missing non-execution observation for %s", callID)
	}
}

// A live run consumes unavailable calls. For explicit CLI submission, archive
// one HTTP fixture turn on a fresh run at the pre-dispatch restart boundary.
func standalonePendingCall(t *testing.T, state, url string, created []byte, tools ...agent.ToolDefinition) agent.Run {
	t.Helper()
	var run agent.Run
	if err := json.Unmarshal(created, &run); err != nil {
		t.Fatal(err)
	}
	store, err := agent.NewStore(state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	user := agent.Message{Role: "user", Content: run.Goal, CreatedAt: run.CreatedAt}
	request := agent.ModelRequest{ID: run.ID + "-0001", PromptHash: run.PromptHash, Messages: []agent.Message{user}, Tools: tools, CreatedAt: time.Now().UTC()}
	provider := agent.OpenAIProvider{BaseURL: url, Model: "fixture"}
	response, err := provider.Complete(context.Background(), request)
	if err != nil || response.StopReason != "tool_calls" || len(response.ToolCalls) != 1 {
		t.Fatalf("expected one provider call: stop=%s calls=%d err=%v", response.StopReason, len(response.ToolCalls), err)
	}
	pending, err := store.Update(run.ID, func(s *agent.Snapshot) error {
		if s.Run.Status != agent.StatusCreated || s.Run.RequestSeq != 0 || len(s.Messages) != 0 {
			return errors.New("pending fixture requires a fresh CLI run")
		}
		now := time.Now().UTC()
		s.Run.Status, s.Run.RequestSeq = agent.StatusWaitingTool, 1
		s.Requests = append(s.Requests, request)
		s.Responses = append(s.Responses, agent.ResponseRecord{RequestID: request.ID, Response: response, CreatedAt: now})
		s.Messages = append(s.Messages, user, agent.Message{Role: "assistant", RequestID: request.ID, ToolCalls: response.ToolCalls, CreatedAt: now})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pending.Run
}

func standaloneReport(content string) string {
	report := agent.ReportText{
		ZhCN: "检查已观察到预期标记。复现使用固定命令，结论仅适用于本次观察；清理状态仍为未知，尚无独立影响验证。",
		En:   "The check observed the expected marker. Reproduction uses the recorded command and the conclusion applies only to this observation. Cleanup remains unknown and independent impact validation is still pending.",
	}
	raw, _ := json.Marshal(map[string]any{"trace_report": report})
	return content + "\n\n```json\n" + string(raw) + "\n```"
}

func TestStandaloneHarnessPreservesRuntimeNotConfiguration(t *testing.T) {
	keep := []string{"PATH=/fixture/bin",
		"TRACE_EXEC_CGROUP_ROOT=/fixture/exec", "TRACE_EXEC_RESOURCE_MODE=process-group", "TRACE_EXEC_MEMORY_BYTES=268435456", "TRACE_EXEC_PIDS=64", "TRACE_EXEC_OUTPUT_BYTES=8388608"}
	input := append(append([]string(nil), keep...), "TRACE_PROVIDER_KEY=private", "TRACE_CONFIG_FILE=/ambient.json",
		"TRACE_MAX_ROUNDS=1", "trace_provider_url=http://ambient.invalid", "TRACE_EXEC_UNRECOGNIZED=drop")
	if got := standaloneEnv(input); !reflect.DeepEqual(got, keep) {
		t.Fatalf("standalone environment mismatch: got=%q want=%q", got, keep)
	}
}

func TestStandaloneHarnessMatchesToolObservationBeforeRuntimeSuffix(t *testing.T) {
	for _, tc := range []struct {
		name     string
		messages []agent.Message
		observed bool
	}{
		{"empty", nil, false},
		{"initial", []agent.Message{{Role: "user", Content: "objective"}}, false},
		{"other_call", []agent.Message{{Role: "tool", ToolCallID: "other"}}, false},
		{"matching_call", []agent.Message{{Role: "tool", ToolCallID: "fixture-call"}}, true},
		{"runtime_suffix", []agent.Message{{Role: "tool", ToolCallID: "fixture-call"}, {Role: "user", Content: "runtime state"}}, true},
		{"audit_suffix", []agent.Message{{Role: "tool", ToolCallID: "fixture-call"}, {Role: "assistant", Content: "reported"}, {Role: "user", Content: "audit continuation"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := standaloneToolObserved(tc.messages, "fixture-call"); got != tc.observed {
				t.Fatalf("observation=%v want=%v", got, tc.observed)
			}
		})
	}
}
