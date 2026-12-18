package agent

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func workspaceSparseFixture(t testing.TB, count int) (*Store, Snapshot) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	created, err := store.Create("sparse event history", "", "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Update(created.Run.ID, func(s *Snapshot) error {
		s.Messages = []Message{{Role: "assistant", RequestID: "archived", Content: "saved assistant response"}}
		s.Responses = []ResponseRecord{{RequestID: "archived"}}
		addEvent(s, "model_request", "archived request", map[string]string{"request_id": "archived"})
		for n := 0; n < count; n++ {
			addEvent(s, "model_stream", "old stream", map[string]any{"request_id": "archived", "delta": StreamDelta{Kind: "text", Text: strings.Repeat("x", 512)}})
		}
		addEvent(s, "model_request", "current request", map[string]string{"request_id": "current"})
		s.Actions = []Action{{RequestID: "current", CallID: "call", Name: "exec"}}
		addEvent(s, "action_started", "current action", map[string]string{"request_id": "current", "call_id": "call"})
		addEvent(s, "tool_output", "live output", map[string]string{"call_id": "call", "content": "retained live text"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, snapshot
}

func TestWorkspaceSparseIndexMatchesColdHeldAndAppend(t *testing.T) {
	store, snapshot := workspaceSparseFixture(t, 4096)
	id := snapshot.Run.ID
	check := func(stage string) {
		t.Helper()
		full, err := store.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		window := workspaceEventOwners(&full)
		for _, event := range full.Events {
			window.add(event)
		}
		expected, err := detachWorkspaceEvents(window.events())
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.Workspace(id)
		if err != nil {
			t.Fatal(err)
		}
		if valueHash(got.Events) != valueHash(expected) {
			t.Fatalf("%s projection differs: got %d events want %d", stage, len(got.Events), len(expected))
		}
	}
	check("cold")
	release := store.HoldEventView(id)
	check("held")
	if err := store.AppendEvents(id, []Event{{Type: "tool_output", Data: map[string]string{"call_id": "call", "content": "appended"}}}); err != nil {
		t.Fatal(err)
	}
	check("held append")
	release()
	check("cold append")
	file, err := os.Open(filepath.Join(store.root, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	generation, err := displayGeneration(file)
	if err != nil {
		t.Fatal(err)
	}
	index, err := readJSONDisplayIndex(filepath.Join(store.root, id+".display"), generation)
	if err != nil || index.Workspace == nil {
		t.Fatalf("sparse index absent after append: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(store.root, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.Index(string(raw), "\"events\"") + len("\"events\"")
	window := workspaceEventOwners(&snapshot)
	reader, size := index.workspaceEventReader(file, int64(prefix), window)
	if reader == nil || size >= generation.Size/4 {
		t.Fatalf("old settled streams were scanned: selected=%d total=%d", size, generation.Size)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatal(err)
	}
	// Older indices remain readable without borrowing a sparse claim.
	index.Workspace = nil
	staged, err := store.stageJSONDisplayIndex(index)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(staged, filepath.Join(store.root, id+".display")); err != nil {
		t.Fatal(err)
	}
	check("legacy index fallback")
}

func TestWorkspaceSparseIndexReplaysOwnershipBeforeTail(t *testing.T) {
	store, snapshot := workspaceSparseFixture(t, 512)
	id := snapshot.Run.ID
	full, err := store.Update(id, func(s *Snapshot) error {
		s.Actions = append(s.Actions, Action{RequestID: "other", CallID: "call", Name: "exec"})
		addEvent(s, "model_request", "overlap", map[string]string{"request_id": "other"})
		addEvent(s, "action_started", "second owner", map[string]string{"request_id": "other", "call_id": "call"})
		for n := 0; n < 1024; n++ {
			addEvent(s, "model_stream", "live stream", map[string]any{"request_id": "other", "delta": StreamDelta{Kind: "text", Text: "x"}})
		}
		for n := 0; n < 220; n++ {
			addEvent(s, "worker_message", "metadata", nil)
		}
		addEvent(s, "tool_output", "ambiguous", map[string]string{"call_id": "call", "content": "do not guess"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	window := workspaceEventOwners(&full)
	for _, event := range full.Events {
		window.add(event)
	}
	expected := window.events()
	got, err := store.Workspace(id)
	if err != nil || valueHash(got.Events) != valueHash(expected) {
		t.Fatalf("sparse ownership replay differs: %v", err)
	}
	for _, event := range got.Events {
		if event.Summary == "ambiguous" {
			raw, err := json.Marshal(event.Data)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "request_id") {
				t.Fatalf("ambiguous owner invented: %s", raw)
			}
			return
		}
	}
	t.Fatal("ambiguous output omitted")
}
