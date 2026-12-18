package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpdatePrefetchOverlapsOneReaderWithWriter(t *testing.T) {
	for _, scenario := range []string{"independent", "same-run", "same-run-sync-error"} {
		t.Run(scenario, func(t *testing.T) {
			store, first := optimisticFixture(t)
			second := first
			if scenario == "independent" {
				other, err := store.Create("other", "", "")
				if err != nil {
					t.Fatal(err)
				}
				second = other.Run.ID
			}
			prefetched := make(chan struct{})
			done := make(chan error, 1)
			syncErr := errors.New("directory sync interrupted")
			firstCalls := 0
			var secondCalls atomic.Int32
			_, firstErr := store.Update(first, func(s *Snapshot) error {
				firstCalls++
				if firstCalls != 1 {
					return errors.New("first callback replayed")
				}
				s.Run.Title = "first commit"
				addEvent(s, "semantic", "first", nil)
				if scenario == "same-run-sync-error" {
					store.syncDirectory = func(string) error {
						store.syncDirectory = nil
						return syncErr
					}
				}
				store.afterUpdatePrefetch = sync.OnceFunc(func() { close(prefetched) })
				go func() {
					_, err := store.Update(second, func(next *Snapshot) error {
						secondCalls.Add(1)
						if second == first && (next.Run.Title != "first commit" || next.Run.EventSeq != 1) {
							return errors.New("second callback saw stale state")
						}
						addEvent(next, "semantic", "second", nil)
						return nil
					})
					done <- err
				}()
				select {
				case <-prefetched:
					if store.updateReadMu.TryLock() {
						store.updateReadMu.Unlock()
						t.Error("a third detached reader could enter behind the writer")
					}
					if secondCalls.Load() != 0 {
						t.Error("callbacks overlapped")
					}
				case <-time.After(5 * time.Second):
					t.Error("prefetch waited for the preceding callback")
				}
				return nil
			})
			if firstCalls == 0 {
				t.Fatalf("first callback skipped: %v", firstErr)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("second update did not finish after the writer returned")
			}
			if scenario == "same-run-sync-error" {
				if !errors.Is(firstErr, syncErr) || !errors.Is(firstErr, ErrSnapshotPublished) {
					t.Fatalf("lost published error: %v", firstErr)
				}
			} else if firstErr != nil {
				t.Fatal(firstErr)
			}
			if firstCalls != 1 || secondCalls.Load() != 1 {
				t.Fatalf("callback counts: %d/%d", firstCalls, secondCalls.Load())
			}
			wantEvents, wantReads := 1, int64(2)
			if first == second {
				wantEvents, wantReads = 2, 3 // Refresh the changed generation outside the file lock.
			}
			var reads int64
			for _, stage := range store.StoreDiagnostics().Stages {
				if stage.Stage == "json_update_prefetch" {
					reads = stage.Samples
				}
			}
			got, err := store.Load(second)
			if err != nil || reads != wantReads || len(got.Events) != wantEvents || got.Events[wantEvents-1].Summary != "second" {
				t.Fatalf("prefetches=%d events=%d err=%v", reads, len(got.Events), err)
			}
		})
	}
}

func TestUpdatePrefetchBoundsHydratedHistory(t *testing.T) {
	store, id := optimisticFixture(t)
	message := Message{ID: "shared", Role: "user", Content: strings.Repeat("x", 128<<10)}
	_, err := store.Update(id, func(s *Snapshot) error {
		for i := 0; i < largeSnapshotBytes/len(message.Content)+1; i++ {
			s.Requests = append(s.Requests, ModelRequest{Messages: []Message{message}})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(store.root, id+".json"))
	if err != nil || info.Size() >= largeSnapshotBytes {
		t.Fatalf("expected small JSON with external history: %v", err)
	}
	rejected := errors.New("reject after inspection")
	_, err = store.Update(id, func(s *Snapshot) error {
		if store.updateReadMu.TryLock() {
			store.updateReadMu.Unlock()
			t.Error("large hydrated history released admission during callback")
		}
		if s.Requests[0].Messages[0].Content != message.Content {
			t.Error("callback lost external history")
		}
		return rejected
	})
	if !errors.Is(err, rejected) || !store.updateReadMu.TryLock() {
		t.Fatalf("rejected update did not release admission: %v", err)
	}
	store.updateReadMu.Unlock()
}

func TestUpdatePrefetchRechecksRequestCASBeforeCallback(t *testing.T) {
	for _, change := range []string{"same-size-and-mtime", "missing"} {
		t.Run(change, func(t *testing.T) {
			store, id := optimisticFixture(t)
			_, err := store.Update(id, func(s *Snapshot) error {
				shared := Message{ID: "m1", Role: "user", Content: "shared"}
				s.Requests = []ModelRequest{
					{ID: "r1", Messages: []Message{shared}},
					{ID: "r2", Messages: []Message{shared, {ID: "m2", Role: "user", Content: "original"}}},
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store.root, id+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var persisted Snapshot
			if err = json.Unmarshal(before, &persisted); err != nil {
				t.Fatal(err)
			}
			body := filepath.Join(store.root, "request_messages", id, persisted.Requests[1].MessageRefs[1])
			store.afterUpdatePrefetch = func() {
				if change == "missing" {
					if err := os.Remove(body); err != nil {
						t.Fatal(err)
					}
					return
				}
				info, err := os.Stat(body)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(body)
				if err != nil {
					t.Fatal(err)
				}
				changed := bytes.Replace(raw, []byte("original"), []byte("tampered"), 1)
				if bytes.Equal(changed, raw) {
					t.Fatal("CAS fixture lacks original content")
				}
				if err = os.WriteFile(body, changed, 0600); err != nil {
					t.Fatal(err)
				}
				if err = os.Chtimes(body, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				current, err := os.Stat(body)
				if err != nil || !sameGeneration(info, current) {
					t.Fatalf("CAS generation changed: %v", err)
				}
			}
			calls := 0
			_, err = store.Update(id, func(s *Snapshot) error {
				calls++
				s.Requests = nil
				return nil
			})
			if calls != 0 || err == nil || (change == "missing" && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("CAS mismatch reached callback: calls=%d err=%v", calls, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("CAS mismatch changed the snapshot: %v", err)
			}
		})
	}
}

func TestUpdatePrefetchRechecksGenerationAfterPurgeRecovery(t *testing.T) {
	store, id := optimisticFixture(t)
	recovered, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	recovered.Run.Title = "restored by rollback"
	raw, err := json.Marshal(recovered)
	if err != nil {
		t.Fatal(err)
	}
	// The live path still matches the pinned file until acquireStoreLock
	// rolls back the interrupted purge and replaces it with the staged Run.
	store.afterUpdatePrefetch = func() {
		stage, err := os.MkdirTemp(store.root, ".run-delete-")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(stage, "run-"+id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	got, err := store.Update(id, func(s *Snapshot) error {
		calls++
		if s.Run.Title != recovered.Run.Title {
			return errors.New("callback missed purge rollback")
		}
		addEvent(s, "semantic", "updated restored generation", nil)
		return nil
	})
	if err != nil || calls != 1 || got.Run.Title != recovered.Run.Title || got.Run.EventSeq != recovered.Run.EventSeq+1 {
		t.Fatalf("calls=%d title=%q cursor=%d err=%v", calls, got.Run.Title, got.Run.EventSeq, err)
	}
}

func TestUpdatePrefetchStopsAtMigrationMarker(t *testing.T) {
	store, id := optimisticFixture(t)
	stop := errors.New("stop before database rename")
	store.afterUpdatePrefetch = func() {
		if err := optimisticLocksFree(store); err != nil {
			t.Fatal(err)
		}
		if err := migrateStoreToSQLite(store.root, func() error { return stop }); !errors.Is(err, stop) {
			t.Fatalf("migration did not reach authority marker: %v", err)
		}
	}
	calls := 0
	_, err := store.Update(id, func(*Snapshot) error { calls++; return nil })
	if err == nil || calls != 0 || !store.updateReadMu.TryLock() {
		t.Fatalf("stale JSON update: calls=%d err=%v", calls, err)
	}
	store.updateReadMu.Unlock()
	current := migrationReopen(t, store.root, true)
	got, err := current.Update(id, func(s *Snapshot) error {
		calls++
		if !current.updateReadMu.TryLock() {
			return errors.New("SQLite writer retained JSON admission")
		}
		current.updateReadMu.Unlock()
		s.Run.Title = "after migration"
		return nil
	})
	if err != nil || calls != 1 || got.Run.Title != "after migration" {
		t.Fatalf("reopened update: calls=%d title=%q err=%v", calls, got.Run.Title, err)
	}
	for _, row := range current.StoreDiagnostics().Stages {
		if row.Stage == "update_admission_wait" || row.Stage == "json_update_prefetch" {
			t.Fatalf("SQLite writer entered JSON preparation: %+v", row)
		}
	}
}
