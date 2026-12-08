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

func TestSemanticSummaryArtifactReadFollowsReasoningCAS(t *testing.T) {
	const thinking = "HISTORICAL_CAS_THINKING_123456789_ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const ordinary = "ORDINARY_CAS_BODY_123456789"
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	first := ToolCall{ID: "read-original", Name: "session_read", Arguments: `{"message_id":"original"}`}
	_, err := store.Update(id, func(s *Snapshot) error {
		s.Prompt = "fixture"
		s.Run.Status = StatusWaitingTool
		s.Run.Context = ContextConfig{WindowTokens: 100000, OutputReserve: 500, KeepRecentTokens: 100}
		s.Messages = []Message{
			{Role: "user", Content: "exact original request"},
			{ID: "original", Role: "assistant", Content: "visible answer", Thinking: strings.Repeat(thinking, 1000)},
			{Role: "assistant", ToolCalls: []ToolCall{first}},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.executeBuiltin(context.Background(), id, first)
	if err != nil || len(s.Actions) != 1 || s.Actions[0].Result.ExitCode != 0 {
		t.Fatalf("initial session_read: %v", err)
	}
	initial := *s.Actions[0].Result
	if initial.Stdout != "" || len(initial.Artifacts) != 1 {
		t.Fatal("initial read must use real stdout CAS")
	}
	originalHash := initial.Artifacts[0].Hash
	original, err := artifactOutput(store.root, initial, "stdout")
	if err != nil {
		t.Fatal(err)
	}
	offset := strings.Index(original, thinking)
	if offset < 0 {
		t.Fatal("thinking absent from original CAS fixture")
	}
	start := len(s.Messages)
	originalMessage, err := a.ReadMessage(id, "original")
	if err != nil {
		t.Fatal(err)
	}
	// Ordinary CAS bytes and its rearchived preview remain ordinary data.
	normal, err := store.PutArtifact("stdout", []byte(strings.Repeat(ordinary, 1000)))
	if err != nil {
		t.Fatal(err)
	}
	var encodedPages []string
	var derivedHash string
	var derivedOriginal string
	var derivedResult ToolResult
	execute := func(hash string, offset, limit int, label string) ToolResult {
		t.Helper()
		call := ToolCall{ID: label, Name: "artifact_read", Arguments: string(mustSummaryJSON(t, map[string]any{"hash": hash, "offset": offset, "limit": limit}))}
		_, err := store.Update(id, func(s *Snapshot) error {
			s.Run.Status = StatusWaitingTool
			s.Messages = append(s.Messages, Message{Role: "assistant", ToolCalls: []ToolCall{call}})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		s, err = a.executeBuiltin(context.Background(), id, call)
		if err != nil || s.Actions[len(s.Actions)-1].Result.ExitCode != 0 {
			t.Fatalf("artifact_read %s: %v", label, err)
		}
		return *s.Actions[len(s.Actions)-1].Result
	}
	for i, span := range [][2]int{{0, len(thinking)}, {0, 17}, {17, len(thinking) - 17}, {0, 12000}} {
		result := execute(originalHash, offset+span[0], span[1], fmt.Sprintf("read-cas-%d", i))
		stdout, err := artifactOutput(store.root, result, "stdout")
		if err != nil {
			t.Fatal(err)
		}
		var page ArtifactSlice
		if err := json.Unmarshal([]byte(stdout), &page); err != nil {
			t.Fatal(err)
		}
		want := original[offset+span[0] : offset+span[0]+span[1]]
		decoded, err := base64.StdEncoding.DecodeString(page.DataBase64)
		if err != nil || string(decoded) != want || page.Content != want || page.Hash != originalHash || page.Offset != int64(offset+span[0]) || page.NextOffset != int64(offset+span[0]+span[1]) {
			t.Fatal("normal artifact_read API bytes or ranges changed")
		}
		read := summaryArtifactRead{Hash: originalHash, Offset: int64(offset + span[0]), Limit: int64(span[1]), source: summaryArtifactSource{root: summaryRootSource(&originalMessage, nil), rootHash: originalHash, bytes: initial.Artifacts[0].Bytes}}
		projected := summaryArtifactReadContent(string(mustSummaryJSON(t, result)), read)
		var projectedResult ToolResult
		if err := json.Unmarshal([]byte(projected), &projectedResult); err != nil {
			t.Fatal(err)
		}
		var metadata map[string]json.RawMessage
		if err := json.Unmarshal([]byte(projectedResult.Stdout), &metadata); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"content", "data_base64"} {
			if _, ok := metadata[key]; ok {
				t.Fatalf("projected CAS page retained %s", key)
			}
		}
		var originalMetadata map[string]json.RawMessage
		if err := json.Unmarshal([]byte(stdout), &originalMetadata); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"hash", "bytes", "offset", "next_offset", "eof"} {
			if string(metadata[key]) != string(originalMetadata[key]) {
				t.Fatalf("projected CAS page changed original %s", key)
			}
		}
		if !strings.Contains(projected, "session_read_source_view") || !strings.Contains(projected, "original CAS page bytes omitted") {
			t.Fatal("CAS page lacked a separate visible source projection")
		}
		for _, ref := range projectedResult.Artifacts {
			if ref.Preview != nil && (ref.Preview.Head.Text != "" || ref.Preview.Tail.Text != "") {
				t.Fatal("projected rearchived page retained raw preview bytes")
			}
		}
		if i < 3 {
			encodedPages = append(encodedPages, page.DataBase64)
		} else {
			if result.Stdout != "" || len(result.Artifacts) != 1 || result.Artifacts[0].Preview == nil {
				t.Fatal("large artifact_read must rearchive with a real preview")
			}
			derivedHash, derivedOriginal, derivedResult = result.Artifacts[0].Hash, stdout, result
			if !strings.Contains(result.Artifacts[0].Preview.Head.Text+result.Artifacts[0].Preview.Tail.Text, thinking) {
				t.Fatal("rearchived fixture preview lacks reasoning")
			}
		}
	}
	derivedOffset := strings.Index(derivedOriginal, thinking)
	if derivedOffset < 0 {
		t.Fatal("derived CAS fixture lacks reasoning")
	}
	derived := execute(derivedHash, derivedOffset, len(thinking), "read-derived-cas")
	var derivedPage ArtifactSlice
	if err := json.Unmarshal([]byte(derived.Stdout), &derivedPage); err != nil || derivedPage.Content != thinking {
		t.Fatalf("normal derived CAS read changed: %v", err)
	}
	normalResult := execute(normal.Hash, 0, len(ordinary), "read-normal-cas")
	var normalPage ArtifactSlice
	if err := json.Unmarshal([]byte(normalResult.Stdout), &normalPage); err != nil || normalPage.Content != ordinary {
		t.Fatalf("normal CAS read: %v", err)
	}
	normalArchived := execute(normal.Hash, 0, 12000, "read-normal-cas-large")
	if normalArchived.Stdout != "" || len(normalArchived.Artifacts) != 1 || normalArchived.Artifacts[0].Preview == nil {
		t.Fatal("ordinary large CAS page must rearchive with preview")
	}
	normalText := summaryToolText(string(mustSummaryJSON(t, normalArchived)), nil, nil)
	if !strings.Contains(normalText, ordinary) {
		t.Fatal("ordinary rearchived CAS preview was suppressed")
	}
	s, err = store.Update(id, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "user", Content: "next"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ledger := string(mustSummaryJSON(t, s.Messages)) + string(mustSummaryJSON(t, s.Actions))
	_, _, _, err = projectSemanticContextMode(&s, nil, "", true)
	var plan *summaryNeeded
	if !errors.As(err, &plan) || len(plan.record.SourceMessageIDs) != len(s.Messages)-1 {
		t.Fatalf("CAS call/result groups cannot advance: %v", err)
	}
	target := len(s.Messages) - 1
	incremental, cut := summaryInput(&s, "previous summary", start, []int{target}, target, 99500)
	if cut != target {
		t.Fatal("incremental summary lost the CAS source chain")
	}
	for _, view := range []string{plan.messages[1].Content, incremental[1].Content} {
		if strings.Contains(view, thinking) {
			t.Fatal("thinking returned through CAS text or rearchived preview")
		}
		for _, encoded := range encodedPages {
			if strings.Contains(view, encoded) {
				t.Fatal("thinking returned through encoded CAS page")
			}
		}
		for _, required := range []string{originalHash, derivedHash, normal.Hash, ordinary, normalPage.DataBase64, "summary_view", "source_view", `"offset":`, `"next_offset":`, `"bytes":`} {
			if !strings.Contains(view, required) {
				t.Fatalf("CAS projection lost locator/view or normal data: %s", required)
			}
		}
	}
	persisted, err := store.Load(id)
	if err != nil || ledger != string(mustSummaryJSON(t, s.Messages))+string(mustSummaryJSON(t, s.Actions)) || ledger != string(mustSummaryJSON(t, persisted.Messages))+string(mustSummaryJSON(t, persisted.Actions)) {
		t.Fatal("summary changed CAS read messages or action receipts")
	}
	for _, check := range []struct {
		result ToolResult
		want   string
	}{{initial, original}, {derivedResult, derivedOriginal}} {
		got, err := artifactOutput(store.root, check.result, "stdout")
		if err != nil || got != check.want {
			t.Fatal("summary changed original CAS bytes")
		}
	}
}
