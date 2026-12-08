package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSemanticSummaryDerivedCASKeepsBoundedRoot(t *testing.T) {
	const thinking = "MULTIGENERATION_REASONING_SENTINEL"
	const visible = "bounded original visible answer"
	const generations = 10
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	first := ToolCall{ID: "read-root", Name: "session_read", Arguments: `{"message_id":"root"}`}
	_, err := store.Update(id, func(s *Snapshot) error {
		s.Prompt = "fixture"
		s.Run.Status = StatusWaitingTool
		s.Run.Context = ContextConfig{WindowTokens: 100000, OutputReserve: 500, KeepRecentTokens: 100}
		s.Messages = []Message{{Role: "user", Content: "exact objective"}, {ID: "root", Role: "assistant", Content: visible + strings.Repeat(`"\`, 800), Thinking: strings.Repeat(thinking, 1000)}, {Role: "assistant", ToolCalls: []ToolCall{first}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.executeBuiltin(context.Background(), id, first)
	if err != nil || len(s.Actions) != 1 || s.Actions[0].Result.ExitCode != 0 || len(s.Actions[0].Result.Artifacts) != 1 {
		t.Fatalf("root real read: %v", err)
	}
	rootMessage, err := a.ReadMessage(id, "root")
	if err != nil {
		t.Fatal(err)
	}
	root := summaryRootSource(&rootMessage, nil)
	if len(root) > 1024 || !strings.Contains(string(root), "bounded original visible answer") || strings.Contains(string(root), thinking) {
		t.Fatal("root visible view is not bounded and reasoning-free")
	}
	rootHash := s.Actions[0].Result.Artifacts[0].Hash
	ref := s.Actions[0].Result.Artifacts[0]
	start := len(s.Messages)
	type savedCAS struct {
		result ToolResult
		stdout string
	}
	var saved []savedCAS
	rootStdout, err := artifactOutput(store.root, *s.Actions[0].Result, "stdout")
	if err != nil {
		t.Fatal(err)
	}
	saved = append(saved, savedCAS{*s.Actions[0].Result, rootStdout})
	var pageHashes, encodedPages []string
	for generation := 0; generation < generations; generation++ {
		call := ToolCall{ID: fmt.Sprintf("read-generation-%d", generation), Name: "artifact_read", Arguments: string(mustSummaryJSON(t, map[string]any{"hash": ref.Hash, "offset": 0, "limit": 12000}))}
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
			t.Fatalf("derived real read %d: %v", generation, err)
		}
		result := *s.Actions[len(s.Actions)-1].Result
		if result.Stdout != "" || len(result.Artifacts) != 1 {
			t.Fatal("each derived page must produce a new real stdout CAS")
		}
		stdout, err := artifactOutput(store.root, result, "stdout")
		if err != nil {
			t.Fatal(err)
		}
		saved = append(saved, savedCAS{result, stdout})
		var originalPage ArtifactSlice
		if err := json.Unmarshal([]byte(stdout), &originalPage); err != nil {
			t.Fatal(err)
		}
		read := summaryArtifactRead{Hash: ref.Hash, Limit: 12000, source: summaryArtifactSource{root: root, rootHash: rootHash, bytes: ref.Bytes}}
		projected := summaryArtifactReadContent(string(mustSummaryJSON(t, result)), read)
		if len(projected) > 4096 || strings.Contains(projected, thinking) || strings.Contains(projected, originalPage.DataBase64) {
			t.Fatalf("generation %d recursively grew or forwarded original bytes: %d", generation, len(projected))
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(projected), &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["session_read_source_view"]) != string(root) {
			t.Fatal("derived page embedded a parent view instead of sharing the exact root")
		}
		var gotRootHash string
		if json.Unmarshal(fields["session_read_root_hash"], &gotRootHash) != nil || gotRootHash != rootHash {
			t.Fatal("derived page changed its immutable root hash")
		}
		var metadata string
		if err := json.Unmarshal(fields["stdout"], &metadata); err != nil {
			t.Fatal(err)
		}
		var projectedPage ArtifactSlice
		if err := json.Unmarshal([]byte(metadata), &projectedPage); err != nil || projectedPage.Hash != originalPage.Hash || projectedPage.Bytes != originalPage.Bytes || projectedPage.Offset != originalPage.Offset || projectedPage.NextOffset != originalPage.NextOffset || projectedPage.EOF != originalPage.EOF {
			t.Fatalf("generation %d changed original page locators: %v", generation, err)
		}
		pageHashes = append(pageHashes, ref.Hash)
		encodedPages = append(encodedPages, originalPage.DataBase64)
		// Only immutable root object bytes and the current source size travel
		// to the next generation; there is no projected parent Content field.
		ref = result.Artifacts[0]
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
		t.Fatalf("derived CAS history cannot advance as complete groups: %v", err)
	}
	target := len(s.Messages) - 1
	incremental, cut := summaryInput(&s, "prior summary", start, []int{target}, target, 99500)
	if cut != target {
		t.Fatal("incremental reconstruction lost root provenance")
	}
	for _, text := range []string{plan.messages[1].Content, incremental[1].Content} {
		if len(text) > (generations+2)*4096 || strings.Contains(text, thinking) || !strings.Contains(text, visible) {
			t.Fatal("multi-generation summary grew recursively or lost its visible root")
		}
		for _, encoded := range encodedPages {
			if encoded == "" || strings.Contains(text, encoded) {
				t.Fatal("multi-generation summary forwarded original encoded bytes")
			}
		}
		for _, hash := range pageHashes {
			if !strings.Contains(text, hash) {
				t.Fatal("derived summary dropped a current page hash")
			}
		}
	}
	persisted, err := store.Load(id)
	if err != nil || ledger != string(mustSummaryJSON(t, s.Messages))+string(mustSummaryJSON(t, s.Actions)) || ledger != string(mustSummaryJSON(t, persisted.Messages))+string(mustSummaryJSON(t, persisted.Actions)) {
		t.Fatal("derived summary changed original messages/actions")
	}
	for _, cas := range saved {
		got, err := artifactOutput(store.root, cas.result, "stdout")
		if err != nil || got != cas.stdout {
			t.Fatal("derived summary changed original CAS bytes")
		}
	}
}
