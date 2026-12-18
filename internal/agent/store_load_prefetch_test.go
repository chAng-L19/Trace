package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func loadPrefetchFixture(t *testing.T) (*Store, Snapshot) {
	t.Helper()
	store, id := optimisticFixture(t)
	snap, err := store.Update(id, func(s *Snapshot) error {
		var tool ToolDefinition
		tool.Type = "function"
		tool.Function.Name = "read"
		message := Message{ID: "m1", Role: "assistant", Content: "original", ToolCalls: []ToolCall{{ID: "call", Name: "read", Arguments: "{}"}}}
		s.Requests = []ModelRequest{
			{ID: "r1", Messages: []Message{message}, Tools: []ToolDefinition{tool}},
			{ID: "r2", Messages: []Message{message}, ContextManifest: &ContextManifest{Bytes: 8}},
		}
		s.Assets = []Asset{{ID: "requires-source-read"}}
		addEvent(s, "semantic", "before", nil)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, snap
}

func TestLoadPrefetchAllowsTelemetryDuringWorkspaceFallback(t *testing.T) {
	for _, mode := range []string{"load", "cold-workspace", "held-messages"} {
		t.Run(mode, func(t *testing.T) {
			store, before := loadPrefetchFixture(t)
			id := before.Run.ID
			read := store.Load
			switch mode {
			case "cold-workspace":
				read = store.Workspace
			case "held-messages":
				release := store.HoldEventView(id)
				defer release()
				read = store.WorkspaceMessages
			}
			ready, resume := make(chan struct{}), make(chan struct{})
			store.afterUpdatePrefetch = func() {
				close(ready)
				<-resume
			}
			var got Snapshot
			done := make(chan error, 1)
			go func() {
				var err error
				got, err = read(id)
				done <- err
			}()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("read skipped the detached root: %v", err)
			case <-time.After(5 * time.Second):
				close(resume)
				t.Fatal("read blocked before prefetch")
			}
			if store.updateReadMu.TryLock() {
				store.updateReadMu.Unlock()
				t.Error("a second detached root could enter")
			}
			if err := optimisticLocksFree(store); err != nil {
				t.Error(err)
			}
			appended := make(chan error, 1)
			go func() {
				appended <- store.AppendEvents(id, []Event{{Type: "model_stream", Summary: "during read"}})
			}()
			select {
			case err := <-appended:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				close(resume)
				select {
				case <-appended:
				case <-time.After(5 * time.Second):
					t.Fatal("telemetry and reader did not release their locks")
				}
				t.Fatal("telemetry blocked behind detached root or workspace view")
			}
			close(resume)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("reader did not complete after publication")
			}
			if got.Run.EventSeq != before.Run.EventSeq+1 || len(got.Events) != len(before.Events)+1 || got.Events[len(before.Events)].Summary != "during read" {
				t.Fatalf("stale generation: cursor=%d events=%d", got.Run.EventSeq, len(got.Events))
			}
			if !reflect.DeepEqual(got.Requests, before.Requests) {
				t.Fatal("generation fallback lost provider history")
			}
		})
	}
}

func TestLoadPrefetchPreservesFullHistoryAndRootAccounting(t *testing.T) {
	store, before := loadPrefetchFixture(t)
	samples := func() map[string]int64 {
		out := make(map[string]int64)
		for _, row := range store.StoreDiagnostics().Stages {
			out[row.Stage] = row.Samples
		}
		return out
	}
	initial := samples()
	got, err := store.Load(before.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Requests, before.Requests) || !reflect.DeepEqual(got.Events, before.Events) || got.Prompt != before.Prompt {
		t.Fatal("Load dropped request bodies, schemas, manifest, events or prompt")
	}
	got.Requests[0].Messages[0].ToolCalls[0].Name = "changed"
	if got.Requests[1].Messages[0].ToolCalls[0].Name != "read" {
		t.Fatal("repeated references share mutable records")
	}
	final := samples()
	for name, want := range map[string]int64{"load_verify": 1, "source_verify": 1, "json_update_prefetch": 0, "update_admission_wait": 0} {
		if delta := final[name] - initial[name]; delta != want {
			t.Fatalf("%s samples increased by %d, want %d", name, delta, want)
		}
	}
}

func TestLoadPrefetchRechecksCASWithUnchangedGeneration(t *testing.T) {
	store, snap := loadPrefetchFixture(t)
	id := snap.Run.ID
	path := filepath.Join(store.root, id+".json")
	before := migrationFile(t, path)
	var saved Snapshot
	if err := json.Unmarshal(before, &saved); err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(store.root, "request_messages", id, saved.Requests[0].MessageRefs[0])
	store.afterUpdatePrefetch = func() {
		info, err := os.Stat(body)
		if err != nil {
			t.Fatal(err)
		}
		raw := migrationFile(t, body)
		changed := bytes.Replace(raw, []byte("original"), []byte("tampered"), 1)
		if bytes.Equal(raw, changed) {
			t.Fatal("missing fixture content")
		}
		if err = os.WriteFile(body, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Chtimes(body, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		current, err := os.Stat(body)
		if err != nil || !sameGeneration(info, current) {
			t.Fatalf("CAS metadata changed: %v", err)
		}
	}
	got, err := store.Load(id)
	if err == nil || got.Run.ID != "" || !bytes.Equal(before, migrationFile(t, path)) {
		t.Fatalf("tampered CAS accepted or snapshot rewritten: id=%q err=%v", got.Run.ID, err)
	}
}

func TestLoadPrefetchRechecksAfterPurgeRecovery(t *testing.T) {
	store, original := loadPrefetchFixture(t)
	id := original.Run.ID
	store.afterUpdatePrefetch = func() {
		stage, err := os.MkdirTemp(store.root, ".run-delete-")
		if err != nil {
			t.Fatal(err)
		}
		var restored Snapshot
		if err = json.Unmarshal(migrationFile(t, filepath.Join(store.root, id+".json")), &restored); err != nil {
			t.Fatal(err)
		}
		restored.Run.Title = "rollback"
		raw, err := json.Marshal(restored)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(stage, "run-"+id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Load(id)
	if err != nil || got.Run.Title != "rollback" || !reflect.DeepEqual(got.Requests, original.Requests) {
		t.Fatalf("read missed recovered generation: title=%q err=%v", got.Run.Title, err)
	}
}

func TestLoadPrefetchRevocationPreservesPublishedError(t *testing.T) {
	_, store, original, ref := catalogFixture(t)
	syncErr := errors.New("directory sync interrupted")
	store.afterUpdatePrefetch = func() {
		if err := os.Remove(filepath.Join(store.root, "artifacts", ref.Hash)); err != nil {
			t.Fatal(err)
		}
		store.syncDirectory = func(string) error { return syncErr }
	}
	store.beforePersist = func(id string) {
		if id == original.Run.ID && store.updateReadMu.TryLock() {
			store.updateReadMu.Unlock()
			t.Error("Load released the shared root budget before revocation publication")
		}
	}
	_, err := store.Load(original.Run.ID)
	if !errors.Is(err, ErrSnapshotPublished) || !errors.Is(err, syncErr) {
		t.Fatalf("lost revocation publication status: %v", err)
	}
	// Inspect the committed generation without another verifying Load.
	persisted, err := store.loadRawLocked(original.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Evidence[0].Verification == "verified" || persisted.Run.EventSeq <= original.Run.EventSeq || !reflect.DeepEqual(persisted.Requests, original.Requests) {
		t.Fatal("revocation lost source invalidation or complete history")
	}
}

func TestLoadPrefetchStopsAtPurgeOrMigration(t *testing.T) {
	for _, change := range []string{"purge", "migration"} {
		t.Run(change, func(t *testing.T) {
			store, id := optimisticFixture(t)
			store.afterUpdatePrefetch = func() {
				if err := optimisticLocksFree(store); err != nil {
					t.Fatal(err)
				}
				if change == "purge" {
					if _, err := store.PurgeRun(id); err != nil {
						t.Fatal(err)
					}
					return
				}
				stop := errors.New("stop at durable migration marker")
				if err := migrateStoreToSQLite(store.root, func() error { return stop }); !errors.Is(err, stop) {
					t.Fatalf("migration did not reach the marker: %v", err)
				}
			}
			got, err := store.Load(id)
			if err == nil || got.Run.ID != "" || (change == "purge" && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("stale JSON read: id=%q err=%v", got.Run.ID, err)
			}
			if !store.updateReadMu.TryLock() {
				t.Fatal("failed read leaked admission")
			}
			store.updateReadMu.Unlock()
			if change == "migration" {
				current := migrationReopen(t, store.root, true)
				current.afterUpdatePrefetch = func() { t.Fatal("SQLite read used the JSON candidate") }
				recovered, err := current.Load(id)
				if err != nil || recovered.Run.ID != id {
					t.Fatalf("SQLite recovery: id=%q err=%v", recovered.Run.ID, err)
				}
			}
		})
	}
}
