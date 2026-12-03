package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceSearchRawReceiptRemainsReadableAfterRestart(t *testing.T) {
	_, store := newTestAgent(t, successProvider{})
	raw := []byte("{\"account\":\"private-account\",\"echo\":\"api-fixture-secret\"}\n")
	ref, err := store.PutArtifact("search_response", raw)
	if err != nil {
		t.Fatal(err)
	}
	// Identical bytes remain readable across reference kinds and store restarts.
	if _, err = store.PutArtifact("stdout", raw); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	a, err := New(reopened, successProvider{}, "")
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "receipt.json")
	if err = os.WriteFile(copyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	pathArgs, _ := json.Marshal(FileRequest{Path: filepath.Join(store.root, "artifacts", ref.Hash), Offset: 40, Limit: 1})
	copyArgs, _ := json.Marshal(FileRequest{Path: copyPath, StartLine: 1, LineCount: 1})
	calls := []ToolCall{
		{ID: "whole", Name: "artifact_read", Arguments: fmt.Sprintf(`{"hash":%q}`, ref.Hash)},
		{ID: "split", Name: "artifact_read", Arguments: fmt.Sprintf(`{"hash":%q,"offset":40,"limit":1}`, ref.Hash)},
		{ID: "eof", Name: "artifact_read", Arguments: fmt.Sprintf(`{"hash":%q,"offset":%d,"limit":1}`, ref.Hash, len(raw))},
		{ID: "path", Name: "read", Arguments: string(pathArgs)},
		{ID: "copy", Name: "read", Arguments: string(copyArgs)},
	}
	a.provider = manualProvider(calls...)
	s, err := a.Run(context.Background(), createTestRun(t, a))
	if err != nil || len(s.Actions) != len(calls) {
		t.Fatalf("builtin chain: actions=%d err=%v", len(s.Actions), err)
	}
	for _, action := range s.Actions {
		if action.Result == nil || action.Result.ExitCode != 0 || action.Result.Error != "" {
			t.Fatalf("receipt read failed: %+v", action)
		}
		var page ArtifactSlice
		if err = json.Unmarshal([]byte(action.Result.Stdout), &page); err != nil {
			t.Fatal(err)
		}
		start, end := 0, len(raw)
		switch action.CallID {
		case "split", "path":
			start, end = 40, 41
		case "eof":
			start = len(raw)
		}
		data, err := base64.StdEncoding.DecodeString(page.DataBase64)
		if err != nil || string(data) != string(raw[start:end]) || page.Content != string(raw[start:end]) || page.Offset != int64(start) || page.NextOffset != int64(end) || page.Bytes != int64(len(raw)) || page.EOF != (end == len(raw)) {
			t.Fatalf("receipt page changed: %+v %v", page, err)
		}
		if action.Name == "artifact_read" && page.Hash != ref.Hash {
			t.Fatalf("receipt CAS identity changed: %+v", page)
		}
	}
	modelMessages, _ := json.Marshal(s.Messages)
	if !strings.Contains(string(modelMessages), base64.StdEncoding.EncodeToString(raw)) {
		t.Fatal("raw receipt missing from model messages")
	}
	page, err := reopened.ReadArtifact(ref.Hash, 40, 1)
	if err != nil || page.Content != string(raw[40:41]) || page.NextOffset != 41 {
		t.Fatalf("CAS page changed: %+v %v", page, err)
	}
	data, err := base64.StdEncoding.DecodeString(page.DataBase64)
	if err != nil || string(data) != page.Content {
		t.Fatal("CAS base64 changed")
	}
	accountRaw := []byte(`{"account":"private"}`)
	account, err := store.PutArtifact("search_response", accountRaw)
	if err != nil {
		t.Fatal(err)
	}
	value, err := a.builtin(context.Background(), "", ToolCall{Name: "artifact_read", Arguments: fmt.Sprintf(`{"hash":%q}`, account.Hash)})
	if err != nil {
		t.Fatal(err)
	}
	if page := value.(ArtifactSlice); page.Content != string(accountRaw) || page.Hash != account.Hash || !page.EOF {
		t.Fatalf("account receipt changed: %+v", page)
	}
}

func TestSourceSearchOrdinaryArtifactsKeepByteAndLineSemantics(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	body := []byte("first\n雪\x00\xfflast\n")
	ref, err := store.PutArtifact("stdout", body)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ordinary.bin")
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"read", "artifact_read"} {
		var reconstructed []byte
		for offset := int64(0); ; {
			arguments, _ := json.Marshal(map[string]any{"path": path, "offset": offset, "limit": 2})
			if tool == "artifact_read" {
				arguments, _ = json.Marshal(map[string]any{"hash": ref.Hash, "offset": offset, "limit": 2})
			}
			value, err := a.builtin(context.Background(), "", ToolCall{Name: tool, Arguments: string(arguments)})
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(value)
			var page ArtifactSlice
			if err = json.Unmarshal(encoded, &page); err != nil {
				t.Fatal(err)
			}
			part, err := base64.StdEncoding.DecodeString(page.DataBase64)
			if err != nil || page.Offset != offset || page.NextOffset != offset+int64(len(part)) || page.Bytes != int64(len(body)) {
				t.Fatalf("page semantics: %+v %v", page, err)
			}
			if tool == "artifact_read" && page.Hash != ref.Hash {
				t.Fatalf("CAS identity changed: %+v", page)
			}
			reconstructed = append(reconstructed, part...)
			if page.EOF {
				break
			}
			if page.NextOffset <= offset {
				t.Fatal("pagination stalled")
			}
			offset = page.NextOffset
		}
		if string(reconstructed) != string(body) {
			t.Fatal("base64 bytes changed")
		}
	}
	for _, tc := range []struct{ line, count, start, end int }{{2, 1, 6, len(body)}, {3, 1, len(body), len(body)}} {
		value, err := fileOperation("read", FileRequest{Path: path, StartLine: tc.line, LineCount: tc.count})
		if err != nil {
			t.Fatal(err)
		}
		page := value.(map[string]any)
		if page["offset"] != tc.start || page["next_offset"] != tc.end || page["content"] != string(body[tc.start:tc.end]) {
			t.Fatalf("line page: %+v", page)
		}
	}
	if _, err = fileOperation("read", FileRequest{Path: path, StartLine: 4}); err == nil {
		t.Fatal("out of range line accepted")
	}
	large := strings.Repeat("x", 1<<20) + "\nlast\n"
	if err = os.WriteFile(path, []byte(large), 0600); err != nil {
		t.Fatal(err)
	}
	value, err := fileOperation("read", FileRequest{Path: path, StartLine: 2, LineCount: 1})
	if err != nil {
		t.Fatal(err)
	}
	if value.(map[string]any)["content"] != "last\n" {
		t.Fatal("long line scan truncated source")
	}
}

func TestSourceSearchBranchQuotaAndDeletedAncestry(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	root := createTestRun(t, a)
	source, err := store.Update(root, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "user", Content: "branch point"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	branch, err := a.Branch(root, source.Messages[len(source.Messages)-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.SetPlan(root, []PlanTask{{ID: "recon", Goal: "collect"}}); err != nil {
		t.Fatal(err)
	}
	child := registerBudgetChild(t, a, root, "recon", "worker")
	if _, err = a.SetPlan(child, []PlanTask{{ID: "nested", Goal: "collect"}}); err != nil {
		t.Fatal(err)
	}
	nested := registerBudgetChild(t, a, child, "nested", "nested-worker")
	request := SourceSearchRequest{Source: "fofa", PageSize: 100}
	config := SearchSourceConfig{MaxRequests: 2, MaxResults: 200}
	for _, id := range []string{root, nested, branch.Run.ID} {
		if ok, err := a.reserveSearchUsage(id, request, config); err != nil || !ok {
			t.Fatalf("quota %s: %v %v", id, ok, err)
		}
	}
	if ok, err := a.reserveSearchUsage(child, request, config); err != nil || ok {
		t.Fatal("worker escaped shared root quota")
	}
	forged := createTestRun(t, a)
	if _, err = store.Update(forged, func(s *Snapshot) error { s.Run.ParentRunID, s.Run.ParentTaskID = root, "unregistered"; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.reserveSearchUsage(forged, request, SearchSourceConfig{MaxRequests: 10, MaxResults: 1000}); err == nil || ok {
		t.Fatal("unregistered ancestry admitted acquisition")
	}
	if _, err = store.Update(root, func(s *Snapshot) error { s.Run.Deleted = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.reserveSearchUsage(branch.Run.ID, request, config); err != nil || !ok {
		t.Fatal("branch depended on deleted source")
	}
	for _, id := range []string{root, child, nested} {
		if ok, err := a.reserveSearchUsage(id, request, SearchSourceConfig{MaxRequests: 10, MaxResults: 1000}); err == nil || ok {
			t.Fatal("deleted ancestor admitted acquisition")
		}
	}
	if _, err = store.Update(child, func(s *Snapshot) error { s.Run.ParentRunID = "missing-parent"; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.reserveSearchUsage(nested, request, config); err == nil || ok {
		t.Fatal("missing ancestor admitted acquisition")
	}
	// A branch's historical source is not execution ancestry, even when absent.
	if _, err = store.Update(branch.Run.ID, func(s *Snapshot) error { s.Run.ParentRunID = "missing-history"; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.reserveSearchUsage(branch.Run.ID, request, SearchSourceConfig{MaxRequests: 3, MaxResults: 300}); err != nil || !ok {
		t.Fatal("branch depended on missing history")
	}
	s, err := store.Load(root)
	if err != nil || s.SearchUsage["fofa"].Requests != 2 {
		t.Fatal("rejected acquisition changed root usage")
	}
}
