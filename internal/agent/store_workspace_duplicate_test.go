package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func workspaceDuplicateRunFixture(t *testing.T, firstName string, first Run, secondName string, second Run, includeSecondDeletedFalse, sourceHint bool) (*Store, string) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	created, err := store.Create("duplicate run", "", "")
	if err != nil {
		t.Fatal(err)
	}
	created, err = store.Load(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	firstDeleted, secondDeleted := first.Deleted, second.Deleted
	first, second = created.Run, created.Run
	first.Deleted, second.Deleted = firstDeleted, secondDeleted
	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if includeSecondDeletedFalse {
		secondJSON = append([]byte(`{"deleted":false,`), secondJSON[1:]...)
	}
	var replacement []byte
	for _, field := range []struct {
		name  string
		value []byte
	}{{firstName, firstJSON}, {secondName, secondJSON}} {
		if len(replacement) != 0 {
			replacement = append(replacement, ',')
		}
		key, err := json.Marshal(field.name)
		if err != nil {
			t.Fatal(err)
		}
		replacement = append(replacement, key...)
		replacement = append(replacement, ':')
		replacement = append(replacement, field.value...)
	}
	raw, err := os.ReadFile(filepath.Join(store.root, created.Run.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	originalRun, err := json.Marshal(created.Run)
	if err != nil {
		t.Fatal(err)
	}
	needle := append([]byte(`"run":`), originalRun...)
	if !bytes.Contains(raw, needle) {
		t.Fatal("canonical run field missing from fixture")
	}
	if sourceHint {
		replacement = append([]byte(`"assets":[{"id":"workspace-source"}],`), replacement...)
	}
	raw = bytes.Replace(raw, needle, replacement, 1)
	if err := os.WriteFile(filepath.Join(store.root, created.Run.ID+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return store, created.Run.ID
}

func assertWorkspaceDuplicateRunState(t *testing.T, store *Store, id string, wantDeleted, held bool) {
	t.Helper()
	path := filepath.Join(store.root, id+".json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	full, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, after) {
		t.Fatal("full Load normalized the duplicate-run fixture before Workspace could read it")
	}
	if full.Run.Deleted != wantDeleted {
		t.Fatalf("full Load deleted=%t, want %t", full.Run.Deleted, wantDeleted)
	}
	if held {
		release := store.HoldEventView(id)
		defer release()
	}
	for name, read := range map[string]func(string) (Snapshot, error){
		"Workspace":         store.Workspace,
		"WorkspaceMessages": store.WorkspaceMessages,
	} {
		got, err := read(id)
		if wantDeleted {
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s exposed deleted run: %v", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(got.Run, full.Run) {
			t.Errorf("%s Run differs from Load: got deleted=%t id=%q, want deleted=%t id=%q", name, got.Run.Deleted, got.Run.ID, full.Run.Deleted, full.Run.ID)
		}
	}
}

func TestWorkspaceDuplicateRunDeletedTrueRetained(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "cold"
		if held {
			name = "held"
		}
		t.Run(name, func(t *testing.T) {
			store, id := workspaceDuplicateRunFixture(t, "run", Run{Deleted: true}, "run", Run{}, false, false)
			assertWorkspaceDuplicateRunState(t, store, id, true, held)
		})
	}
}

func TestWorkspaceDuplicateRunTrueThenFalseMatchesLoad(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "cold"
		if held {
			name = "held"
		}
		t.Run(name, func(t *testing.T) {
			store, id := workspaceDuplicateRunFixture(t, "run", Run{Deleted: true}, "run", Run{}, true, true)
			assertWorkspaceDuplicateRunState(t, store, id, false, held)
		})
	}
}

func TestWorkspaceDuplicateRunCaseVariantMatchesLoad(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "cold"
		if held {
			name = "held"
		}
		t.Run(name, func(t *testing.T) {
			store, id := workspaceDuplicateRunFixture(t, "run", Run{Deleted: true}, "RUN", Run{}, false, false)
			assertWorkspaceDuplicateRunState(t, store, id, true, held)
		})
	}
}

func TestSQLiteWorkspaceFallbackRechecksConcurrentDeletion(t *testing.T) {
	reader := sqliteTestStore(t)
	created, err := reader.Create("sqlite fallback", "", "")
	if err != nil {
		t.Fatal(err)
	}
	id := created.Run.ID
	if _, err := reader.Update(id, func(snap *Snapshot) error {
		snap.Assets = []Asset{{ID: "fallback-source"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	deleter, err := NewStore(reader.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleter.Close() })
	called := false
	reader.beforeRecordedRead = func(readID string) {
		called = true
		if readID != id {
			t.Errorf("fallback hook got run %q, want %q", readID, id)
		}
		if _, err := deleter.Update(id, func(snap *Snapshot) error {
			snap.Run.Deleted = true
			return nil
		}); err != nil {
			t.Errorf("delete during fallback read: %v", err)
		}
	}
	_, err = reader.Workspace(id)
	if !called {
		t.Fatal("SQLite source fallback did not invoke its read interleave hook")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace returned deleted run after fallback: %v", err)
	}
}
