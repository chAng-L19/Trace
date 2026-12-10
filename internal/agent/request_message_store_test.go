package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRequestMessagesPersistByReferenceAndHydrate(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	want := []Message{{ID: "m1", Role: "user", Content: "shared request history", CreatedAt: time.Unix(1, 0).UTC()}, {ID: "m2", Role: "assistant", Content: "reply", CreatedAt: time.Unix(2, 0).UTC()}}
	saved, err := store.Update(created.Run.ID, func(s *Snapshot) error {
		s.Requests = []ModelRequest{{ID: "r1", Messages: append([]Message(nil), want...)}, {ID: "r2", Messages: append([]Message(nil), want...)}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for index, request := range saved.Requests {
		if !reflect.DeepEqual(request.Messages, want) || len(request.MessageRefs) != 0 {
			t.Fatalf("returned request %d lost its in-memory messages: %+v", index, request)
		}
	}
	raw, err := os.ReadFile(filepath.Join(store.root, created.Run.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted struct {
		Requests []struct {
			Messages json.RawMessage `json:"messages"`
			Refs     []string        `json:"message_refs"`
		} `json:"requests"`
	}
	if err = json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Requests) != 2 || len(persisted.Requests[0].Refs) != len(want) || len(persisted.Requests[1].Refs) != len(want) || string(persisted.Requests[0].Messages) != "null" {
		t.Fatalf("request bodies were not externalized: %s", raw)
	}
	if !reflect.DeepEqual(persisted.Requests[0].Refs, persisted.Requests[1].Refs) {
		t.Fatal("identical messages did not share content references")
	}
	entries, err := os.ReadDir(filepath.Join(store.root, "request_messages", created.Run.ID))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(want) {
		t.Fatalf("stored %d unique messages, want %d", len(entries), len(want))
	}
	loaded, err := store.Load(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, request := range loaded.Requests {
		if !reflect.DeepEqual(request.Messages, want) || len(request.MessageRefs) != 0 {
			t.Fatalf("request %d did not hydrate exactly: %+v", i, request)
		}
	}
}

func TestRequestMessageStoreReadsLegacyInlineSnapshot(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	want := []Message{{ID: "legacy", Role: "user", Content: "inline history"}}
	if _, err = store.Update(created.Run.ID, func(s *Snapshot) error {
		s.Requests = []ModelRequest{{ID: "legacy-request", Messages: want}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := store.loadRawLocked(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	snap.Requests[0].MessageRefs = nil
	snap.Requests[0].Messages = want
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(store.root, created.Run.ID+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Requests) != 1 || !reflect.DeepEqual(loaded.Requests[0].Messages, want) {
		t.Fatalf("legacy inline request changed: %+v", loaded.Requests)
	}
}

func TestRequestMessagesPersistThroughSQLiteMigration(t *testing.T) {
	root := t.TempDir()
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	want := []Message{{ID: "m1", Role: "user", Content: "persisted before migration"}}
	if _, err = store.Update(created.Run.ID, func(s *Snapshot) error {
		s.Requests = []ModelRequest{{ID: "request", Messages: want}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	if err = MigrateStoreToSQLite(root); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := store.Load(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Requests) != 1 || !reflect.DeepEqual(loaded.Requests[0].Messages, want) {
		t.Fatalf("request history changed across SQLite migration: %+v", loaded.Requests)
	}
	workspace, err := store.Workspace(created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(workspace.Requests) != 1 || len(workspace.Requests[0].Messages) != 0 || len(workspace.Requests[0].MessageRefs) != 1 {
		t.Fatalf("SQLite workspace did not preserve the request history projection: %+v", workspace.Requests)
	}
}

func TestRequestMessageCleanupRemovesAbandonedTempFiles(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.root, "request_messages", created.Run.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	temporary := filepath.Join(dir, ".request-message-abandoned")
	if err = os.WriteFile(temporary, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = removeRequestMessageDirectory(dir); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("abandoned request directory remains: %v", err)
	}
}

func TestPermanentDeleteRemovesRequestMessageDirectoryImmediately(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(created.Run.ID, func(s *Snapshot) error {
		s.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "private history"}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.root, "request_messages", created.Run.ID)
	if _, err = os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	result, err := store.PurgeRun(created.Run.ID)
	if err != nil || !result.Deleted || !result.Permanent {
		t.Fatalf("permanent delete: result=%+v err=%v", result, err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("request history directory remains after delete: %v", err)
	}
}
func TestRequestMessagePurgeEntrySupportsLegacyRunIDs(t *testing.T) {
	for _, runID := range []string{"legacy-run-id", "0123456789abcdef0123456789abcdef"} {
		name := requestMessagePurgeEntry(runID)
		got, ok := requestMessageRunIDFromPurgeEntry(name)
		if !ok || got != runID {
			t.Fatalf("encoded run ID %q: got %q, valid=%v", runID, got, ok)
		}
	}
	legacy := "req-0123456789abcdef0123456789abcdef"
	if got, ok := requestMessageRunIDFromPurgeEntry(legacy); !ok || got != strings.TrimPrefix(legacy, "req-") {
		t.Fatalf("legacy purge entry: got %q, valid=%v", got, ok)
	}
	for _, invalid := range []string{"req-v2-", "req-v2-Li4", "req-../outside", "req-v2-Lw"} {
		if _, ok := requestMessageRunIDFromPurgeEntry(invalid); ok {
			t.Fatalf("accepted invalid purge entry %q", invalid)
		}
	}
}

func TestPermanentDeleteRejectsRequestMessageRootSymlink(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outsideRun := filepath.Join(outside, created.Run.ID)
	if err = os.Mkdir(outsideRun, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outsideRun, "must-survive")
	if err = os.WriteFile(sentinel, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(store.root, "request_messages")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err = store.PurgeRun(created.Run.ID); err == nil {
		t.Fatal("purge accepted a symlinked request history root")
	}
	if _, err = os.Stat(sentinel); err != nil {
		t.Fatalf("outside request history was changed: %v", err)
	}
}

func TestRequestMessagePurgeRecovery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/committed-%v", backend, committed), func(t *testing.T) {
				root := t.TempDir()
				if backend == "sqlite" {
					if err := MigrateStoreToSQLite(root); err != nil {
						t.Fatal(err)
					}
				}
				store, err := NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				created, err := store.Create("goal", "prompt", "hash")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Update(created.Run.ID, func(s *Snapshot) error {
					s.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "history"}}}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				requestDir := filepath.Join(root, "request_messages", created.Run.ID)
				stage, err := os.MkdirTemp(root, ".run-delete-")
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Rename(requestDir, filepath.Join(stage, requestMessagePurgeEntry(created.Run.ID))); err != nil {
					t.Fatal(err)
				}
				if backend == "json" {
					runEntry := "run-" + created.Run.ID + ".json"
					if stagedRunID(runEntry) != created.Run.ID {
						t.Fatalf("staged run ID parser mismatch: entry=%q parsed=%q want=%q", runEntry, stagedRunID(runEntry), created.Run.ID)
					}
					if err = os.Rename(filepath.Join(root, created.Run.ID+".json"), filepath.Join(stage, runEntry)); err != nil {
						t.Fatal(err)
					}
					if committed {
						err = commitRunPurge(stage)
					}
				} else if committed {
					err = store.sqliteCommitPurge(stage, []string{created.Run.ID})
				}
				if err != nil {
					t.Fatal(err)
				}
				if err = store.Close(); err != nil {
					t.Fatal(err)
				}
				recovered, err := NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				defer recovered.Close()
				if committed {
					if _, err = recovered.Load(created.Run.ID); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("committed deletion restored run: %v", err)
					}
					if _, err = os.Stat(requestDir); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("committed deletion restored request history: %v", err)
					}
				} else {
					if _, err = recovered.Load(created.Run.ID); err != nil {
						t.Fatalf("uncommitted deletion lost run: %v", err)
					}
					if _, err = os.Stat(filepath.Join(requestDir, "")); err != nil {
						t.Fatalf("uncommitted deletion lost request history: %v", err)
					}
				}
				if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("purge stage not recovered: %v", err)
				}
			})
		}
	}
}

func TestUncommittedRequestHistoryRecoveryPreservesOccupiedTarget(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, targetHasFile := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/target-file-%v", backend, targetHasFile), func(t *testing.T) {
				root := t.TempDir()
				if backend == "sqlite" {
					if err := MigrateStoreToSQLite(root); err != nil {
						t.Fatal(err)
					}
				}
				store, err := NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				created, err := store.Create("goal", "prompt", "hash")
				if err != nil {
					t.Fatal(err)
				}
				other, err := store.Create("unrelated", "prompt", "hash")
				if err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(root, "request_messages", created.Run.ID)
				if err = os.MkdirAll(target, 0700); err != nil {
					t.Fatal(err)
				}
				if targetHasFile {
					if err = os.WriteFile(filepath.Join(target, strings.Repeat("b", 32)), []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				stage, err := os.MkdirTemp(root, ".run-delete-")
				if err != nil {
					t.Fatal(err)
				}
				staged := filepath.Join(stage, requestMessagePurgeEntry(created.Run.ID))
				if err = os.Mkdir(staged, 0700); err != nil {
					t.Fatal(err)
				}
				stagedFile := filepath.Join(staged, strings.Repeat("a", 32))
				if err = os.WriteFile(stagedFile, []byte("restore"), 0600); err != nil {
					t.Fatal(err)
				}
				if backend == "json" {
					if err = os.Rename(filepath.Join(root, created.Run.ID+".json"), filepath.Join(stage, "run-"+created.Run.ID+".json")); err != nil {
						t.Fatal(err)
					}
				}
				if err = store.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				if _, err = reopened.Load(other.Run.ID); err != nil {
					t.Fatalf("occupied request target blocked unrelated Store read: %v", err)
				}
				if backend == "json" {
					if _, err = reopened.Load(created.Run.ID); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("conflicted staged snapshot became visible: %v", err)
					}
				}
				if _, err = os.Stat(stage); err != nil {
					t.Fatalf("conflicting stage was not retained: %v", err)
				}
				if targetHasFile {
					content, readErr := os.ReadFile(filepath.Join(target, strings.Repeat("b", 32)))
					if readErr != nil || string(content) != "keep" {
						t.Fatalf("occupied target was overwritten: content=%q err=%v", content, readErr)
					}
					if err = os.Remove(filepath.Join(target, strings.Repeat("b", 32))); err != nil {
						t.Fatal(err)
					}
				}
				if err = os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if _, err = reopened.Load(created.Run.ID); err != nil {
					t.Fatalf("recovery did not retry after resolving target conflict: %v", err)
				}
				content, err := os.ReadFile(filepath.Join(target, strings.Repeat("a", 32)))
				if err != nil || string(content) != "restore" {
					t.Fatalf("staged request history not restored: content=%q err=%v", content, err)
				}
				if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("resolved stage not removed: %v", err)
				}
			})
		}
	}
}

func TestPurgeRecoveryRemovesStagedRequestHistorySymlinkWithoutFollowing(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/committed-%v", backend, committed), func(t *testing.T) {
				root := t.TempDir()
				if backend == "sqlite" {
					if err := MigrateStoreToSQLite(root); err != nil {
						t.Fatal(err)
					}
				}
				store, err := NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				created, err := store.Create("goal", "prompt", "hash")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Update(created.Run.ID, func(snapshot *Snapshot) error {
					snapshot.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "history"}}}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				stage, err := os.MkdirTemp(root, ".run-delete-")
				if err != nil {
					t.Fatal(err)
				}
				outside := t.TempDir()
				sentinel := filepath.Join(outside, "must-survive")
				if err = os.WriteFile(sentinel, []byte("outside"), 0600); err != nil {
					t.Fatal(err)
				}
				entry := requestMessagePurgeEntry(created.Run.ID)
				if err = os.Symlink(outside, filepath.Join(stage, entry)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if err = os.RemoveAll(filepath.Join(stage, entry)); err != nil {
					t.Fatal(err)
				}
				if err = os.Rename(filepath.Join(root, "request_messages", created.Run.ID), filepath.Join(stage, entry)); err != nil {
					t.Fatal(err)
				}
				if err = os.RemoveAll(filepath.Join(stage, entry)); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(outside, filepath.Join(stage, entry)); err != nil {
					t.Fatal(err)
				}
				if backend == "json" {
					if err = os.Rename(filepath.Join(root, created.Run.ID+".json"), filepath.Join(stage, "run-"+created.Run.ID+".json")); err != nil {
						t.Fatal(err)
					}
				}
				if committed {
					if backend == "json" {
						err = commitRunPurge(stage)
					} else {
						err = store.sqliteCommitPurge(stage, []string{created.Run.ID})
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if err = store.Close(); err != nil {
					t.Fatal(err)
				}
				recovered, err := NewStore(root)
				if err != nil {
					t.Fatalf("staged symlink blocked Store recovery: %v", err)
				}
				if _, err = os.Stat(sentinel); err != nil {
					t.Fatalf("recovery followed staged symlink: %v", err)
				}
				if committed {
					if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("committed staged symlink did not recover: %v", err)
					}
				} else {
					if info, statErr := os.Lstat(filepath.Join(stage, entry)); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
						t.Fatalf("staged symlink marker was not retained: info=%v err=%v", info, statErr)
					}
					if _, err = os.Stat(stage); err != nil {
						t.Fatalf("damaged run stage was not retained: %v", err)
					}
					if backend == "json" {
						if _, err = os.Stat(filepath.Join(root, created.Run.ID+".json")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("damaged run snapshot was published to store root: %v", err)
						}
						if _, err = os.Stat(filepath.Join(stage, "run-"+created.Run.ID+".json")); err != nil {
							t.Fatalf("damaged run snapshot was not retained in stage: %v", err)
						}
					}
				}
				_, err = recovered.Load(created.Run.ID)
				if committed && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("committed symlink purge restored run: %v", err)
				}
				if !committed && err == nil {
					t.Fatal("uncommitted recovery published a run with missing request history")
				}
				if !committed {
					if err = recovered.Close(); err != nil {
						t.Fatal(err)
					}
					recovered, err = NewStore(root)
					if err != nil {
						t.Fatalf("second recovery failed: %v", err)
					}
					defer recovered.Close()
					if _, err = os.Lstat(filepath.Join(stage, entry)); err != nil {
						t.Fatalf("second recovery lost its symlink marker: %v", err)
					}
					if backend == "json" {
						if _, err = os.Stat(filepath.Join(root, created.Run.ID+".json")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("second recovery published damaged run snapshot: %v", err)
						}
					}
				} else {
					defer recovered.Close()
				}
			})
		}
	}
}

func TestCommittedRequestHistoryCleanupRetryDoesNotBlockStore(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			if backend == "sqlite" {
				if err := MigrateStoreToSQLite(root); err != nil {
					t.Fatal(err)
				}
			}
			store, err := NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			deleted, err := store.Create("delete", "prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			other, err := store.Create("keep", "prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Update(deleted.Run.ID, func(s *Snapshot) error {
				s.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "history"}}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			requestDir := filepath.Join(root, "request_messages", deleted.Run.ID)
			stage, err := os.MkdirTemp(root, ".run-delete-")
			if err != nil {
				t.Fatal(err)
			}
			stagedHistory := filepath.Join(stage, requestMessagePurgeEntry(deleted.Run.ID))
			if err = os.Mkdir(stagedHistory, 0700); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(requestDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				content, readErr := os.ReadFile(filepath.Join(requestDir, entry.Name()))
				if readErr == nil {
					readErr = os.WriteFile(filepath.Join(stagedHistory, entry.Name()), content, 0600)
				}
				if readErr != nil {
					t.Fatal(readErr)
				}
			}
			if backend == "json" {
				if err = os.Rename(filepath.Join(root, deleted.Run.ID+".json"), filepath.Join(stage, "run-"+deleted.Run.ID+".json")); err == nil {
					err = commitRunPurge(stage)
				}
			} else {
				err = store.sqliteCommitPurge(stage, []string{deleted.Run.ID})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(requestDir, 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Chmod(requestDir, 0700)
			})
			probe := filepath.Join(requestDir, strings.Repeat("a", 32))
			if err = os.WriteFile(probe, []byte("probe"), 0600); err == nil {
				_ = os.Remove(probe)
				_ = os.Chmod(requestDir, 0700)
				t.Skip("filesystem owner override bypasses directory permissions")
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(root)
			if err != nil {
				t.Fatalf("pending request cleanup blocked Store open: %v", err)
			}
			defer reopened.Close()
			if _, err = reopened.Load(other.Run.ID); err != nil {
				t.Fatalf("pending request cleanup blocked unrelated run: %v", err)
			}
			if _, err = os.Stat(stage); err != nil {
				t.Fatalf("pending stage not retained for retry: %v", err)
			}
			if err = os.Chmod(requestDir, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err = reopened.Load(other.Run.ID); err != nil {
				t.Fatalf("Store failed after cleanup became possible: %v", err)
			}
			if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pending purge was not retried: %v", err)
			}
		})
	}
}

func TestRequestMessageOperationsRejectSymlinkedDirectories(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	created, err := store.Create("goal", "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	if err = os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	requestRoot := filepath.Join(store.root, "request_messages")
	if err = os.Symlink(outside, requestRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err = store.writeRequestMessage(created.Run.ID, []byte("body"), true); err == nil {
		t.Fatal("write followed a symlinked request history root")
	}
	if _, err = store.readRequestMessage(created.Run.ID, strings.Repeat("a", 64)); err == nil {
		t.Fatal("read followed a symlinked request history root")
	}
	if err = store.pruneRequestMessages(Snapshot{Run: Run{ID: created.Run.ID}}); err == nil {
		t.Fatal("prune followed a symlinked request history root")
	}
	if err = os.Remove(requestRoot); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(requestRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(requestRoot, created.Run.ID)); err != nil {
		t.Skipf("run-directory symlink unavailable: %v", err)
	}
	if _, err = store.writeRequestMessage(created.Run.ID, []byte("body"), true); err == nil {
		t.Fatal("write followed a symlinked run directory")
	}
	if _, err = store.readRequestMessage(created.Run.ID, strings.Repeat("a", 64)); err == nil {
		t.Fatal("read followed a symlinked run directory")
	}
	if err = store.pruneRequestMessages(Snapshot{Run: Run{ID: created.Run.ID}}); err == nil {
		t.Fatal("prune followed a symlinked run directory")
	}
	content, err := os.ReadFile(sentinel)
	if err != nil || string(content) != "keep" {
		t.Fatalf("outside data changed: content=%q err=%v", content, err)
	}
}

func TestUncommittedRequestHistoryRecoveryDeduplicatesPartiallyRemovedDirectories(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			if backend == "sqlite" {
				if err := MigrateStoreToSQLite(root); err != nil {
					t.Fatal(err)
				}
			}
			store, err := NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			created, err := store.Create("goal", "prompt", "hash")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Update(created.Run.ID, func(snapshot *Snapshot) error {
				snapshot.Requests = []ModelRequest{{ID: "request", Messages: []Message{{Role: "user", Content: "history"}, {Role: "assistant", Content: "reply"}}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			requestDir := filepath.Join(root, "request_messages", created.Run.ID)
			stage, err := os.MkdirTemp(root, ".run-delete-")
			if err != nil {
				t.Fatal(err)
			}
			staged := filepath.Join(stage, requestMessagePurgeEntry(created.Run.ID))
			if err = os.Mkdir(staged, 0700); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(requestDir)
			if err != nil {
				t.Fatal(err)
			}
			for index, entry := range entries {
				if index == len(entries)-1 {
					continue
				}
				content, readErr := os.ReadFile(filepath.Join(requestDir, entry.Name()))
				if readErr == nil {
					readErr = os.WriteFile(filepath.Join(staged, entry.Name()), content, 0600)
				}
				if readErr != nil {
					t.Fatal(readErr)
				}
			}
			if backend == "json" {
				if err = os.Rename(filepath.Join(root, created.Run.ID+".json"), filepath.Join(stage, "run-"+created.Run.ID+".json")); err != nil {
					t.Fatal(err)
				}
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			recovered, err := NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			defer recovered.Close()
			if _, err = recovered.Load(created.Run.ID); err != nil {
				t.Fatalf("recovery did not restore the run: %v", err)
			}
			if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("identical duplicate history did not converge: %v", err)
			}
			if _, err = os.Stat(requestDir); err != nil {
				t.Fatalf("recovery removed source history: %v", err)
			}
		})
	}
}

func TestMoveRequestMessageDirectoryNeverReplacesTarget(t *testing.T) {
	root := t.TempDir()
	sourceParent := filepath.Join(root, "source")
	targetParent := filepath.Join(root, "target")
	if err := os.Mkdir(sourceParent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(targetParent, 0700); err != nil {
		t.Fatal(err)
	}
	for directory, content := range map[string]string{sourceParent: "source", targetParent: "target"} {
		child := filepath.Join(directory, "run")
		if err := os.Mkdir(child, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(child, strings.Repeat("a", 32)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := moveRequestMessageDirectory(sourceParent, "run", targetParent, "run"); err == nil {
		t.Fatal("directory move replaced an existing target")
	}
	for directory, want := range map[string]string{sourceParent: "source", targetParent: "target"} {
		content, err := os.ReadFile(filepath.Join(directory, "run", strings.Repeat("a", 32)))
		if err != nil || string(content) != want {
			t.Fatalf("directory %s changed: content=%q err=%v", directory, content, err)
		}
	}
}
