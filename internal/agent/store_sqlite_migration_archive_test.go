package agent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func migrationFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func migrationMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected absent %s: %v", path, err)
		}
	}
}

func migrationReopen(t *testing.T, root string, sqlite bool) *Store {
	t.Helper()
	s, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if s.sqlite != sqlite {
		t.Fatalf("SQLite authority=%v, want %v", s.sqlite, sqlite)
	}
	return s
}

func TestSQLiteMigrationArchivePreflightsAllDestinations(t *testing.T) {
	for _, kind := range []string{"file", "dangling-link"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "dangling-link" && runtime.GOOS == "windows" {
				t.Skip("symlink fixture requires an unprivileged Unix symlink")
			}
			root := t.TempDir()
			s := migrationReopen(t, root, false)
			var ids []string
			original := map[string][]byte{}
			for _, goal := range []string{"first", "second"} {
				r, err := s.Create(goal, "", "")
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, r.Run.ID)
				original[r.Run.ID] = migrationFile(t, filepath.Join(root, r.Run.ID+".json"))
			}
			sort.Strings(ids)
			backup := filepath.Join(root, "sqlite-migration-json-backup")
			if err := os.Mkdir(backup, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(backup, ids[1]+".json")
			if kind == "file" {
				if err := os.WriteFile(target, []byte("previous backup"), 0400); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink("absent-target", target); err != nil {
				t.Fatal(err)
			}
			if err := migrateStoreToSQLite(root, func() error { t.Fatal("authority marker published despite collision"); return nil }); !errors.Is(err, os.ErrExist) {
				t.Fatalf("destination collision: %v", err)
			}
			migrationMissing(t, filepath.Join(root, sqliteStoreName), filepath.Join(root, sqliteStoreMarker), filepath.Join(backup, ids[0]+".json"))
			for _, id := range ids {
				if !bytes.Equal(migrationFile(t, filepath.Join(root, id+".json")), original[id]) {
					t.Fatalf("source %s changed", id)
				}
			}
			if kind == "file" {
				if string(migrationFile(t, target)) != "previous backup" {
					t.Fatal("old backup overwritten")
				}
			} else if dest, err := os.Readlink(target); err != nil || dest != "absent-target" {
				t.Fatalf("replaced dangling backup: %q %v", dest, err)
			}
			migrationReopen(t, root, false)
		})
	}
}

func TestSQLiteMigrationArchiveCollisionAfterMarkerKeepsAuthorityReadable(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		name := "normal"
		if interrupt {
			name = "recovery"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			old := migrationReopen(t, root, false)
			r, err := old.Create("original", "", "")
			if err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(root, r.Run.ID+".json")
			raw := migrationFile(t, source)
			target := filepath.Join(root, "sqlite-migration-json-backup", r.Run.ID+".json")
			stop := errors.New("stop after marker")
			err = migrateStoreToSQLite(root, func() error {
				if e := os.WriteFile(target, []byte("other inode"), 0400); e != nil {
					t.Fatal(e)
				}
				if interrupt {
					return stop
				}
				return nil
			})
			want := os.ErrExist
			if interrupt {
				want = stop
			}
			if !errors.Is(err, want) {
				t.Fatalf("expected %v, got %v", want, err)
			}
			s := migrationReopen(t, root, true)
			if _, err = old.Update(r.Run.ID, func(*Snapshot) error { t.Fatal("old JSON callback called"); return nil }); err == nil {
				t.Fatal("old JSON writer accepted")
			}
			if _, err = s.Update(r.Run.ID, func(snap *Snapshot) error { snap.Run.Goal = "SQLite only"; return nil }); err != nil {
				t.Fatal(err)
			}
			got, err := migrationReopen(t, root, true).Load(r.Run.ID)
			if err != nil || got.Run.Goal != "SQLite only" {
				t.Fatal(got.Run.Goal, err)
			}
			if !bytes.Equal(migrationFile(t, source), raw) || string(migrationFile(t, target)) != "other inode" {
				t.Fatal("collision changed one of the originals")
			}
			// The operator moves the foreign backup aside; the next open archives the exact JSON source.
			if err = os.Rename(target, target+".saved"); err != nil {
				t.Fatal(err)
			}
			migrationReopen(t, root, true)
			migrationMissing(t, source, filepath.Join(root, r.Run.ID+".display"))
			if !bytes.Equal(migrationFile(t, target), raw) || string(migrationFile(t, target+".saved")) != "other inode" {
				t.Fatal("retry did not keep both originals")
			}
		})
	}
}

func TestSQLiteMigrationArchiveResumesLinkedOriginal(t *testing.T) {
	root := t.TempDir()
	old := migrationReopen(t, root, false)
	r, err := old.Create("linked", "", "")
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, r.Run.ID+".json")
	raw := migrationFile(t, source)
	target := filepath.Join(root, "sqlite-migration-json-backup", r.Run.ID+".json")
	stop := errors.New("interrupted with two names")
	err = migrateStoreToSQLite(root, func() error {
		if e := os.Link(source, target); e != nil {
			t.Fatal(e)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		migrationReopen(t, root, true)
		migrationMissing(t, source)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(migrationFile(t, target), raw) || (runtime.GOOS != "windows" && info.Mode().Perm() != 0400) {
		t.Fatal("backup bytes or mode changed", info.Mode())
	}
}

func TestSQLiteMigrationArchiveLocksOnlyRealRuns(t *testing.T) {
	root := t.TempDir()
	s := migrationReopen(t, root, false)
	ids := []string{strings.Repeat("1", 32), strings.Repeat("2", 32)}
	for _, id := range ids {
		if _, err := s.createInitializedWithID(id, "run", "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	// .store.json would alias the store fence if locked as a Run.
	for _, name := range []string{".store.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	backup := filepath.Join(root, "sqlite-migration-json-backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(backup, "config.json")
	if err := os.WriteFile(foreign, []byte("unrelated backup"), 0400); err != nil {
		t.Fatal(err)
	}
	unlock, err := s.AcquireRunLock(ids[1])
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err = MigrateStoreToSQLite(root); !errors.Is(err, ErrRunLockBusy) {
		t.Fatalf("locked real Run: %v", err)
	}
	migrationMissing(t, filepath.Join(root, sqliteStoreName), filepath.Join(root, sqliteStoreMarker), filepath.Join(root, "config.lock"))
	unlock()
	if err = MigrateStoreToSQLite(root); err != nil {
		t.Fatal(err)
	}
	current := migrationReopen(t, root, true)
	for _, id := range ids {
		if _, err = current.Load(id); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".store.json", "config.json"} {
		if string(migrationFile(t, filepath.Join(root, name))) != "{}" {
			t.Fatal(name)
		}
	}
	if string(migrationFile(t, foreign)) != "unrelated backup" {
		t.Fatal("non-Run backup changed")
	}
	migrationMissing(t, filepath.Join(backup, ".store.json"), filepath.Join(root, "config.lock"))
}

func TestSQLiteMigrationArchiveDefersCommittedJSONPurge(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("requires the unprivileged Linux service user for the actual unlink permission fault")
	}
	root := t.TempDir()
	s := migrationReopen(t, root, false)
	a, err := s.Create("delete", "", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create("keep", "", "")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := s.ensureRunWorkdir(a.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "blocked")
	if err = os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(blocked, "payload"), []byte("owned by A"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		matches, e := filepath.Glob(filepath.Join(root, ".run-delete-*", filepath.Base(dir), "blocked"))
		if e != nil {
			t.Error(e)
		}
		for _, p := range append(matches, blocked) {
			if e = os.Chmod(p, 0700); e != nil && !errors.Is(e, os.ErrNotExist) {
				t.Error(e)
			}
		}
	})
	// Keep the directory being renamed writable. Only the post-commit unlink needs write access to blocked.
	if err = os.Chmod(blocked, 0500); err != nil {
		t.Fatal(err)
	}
	result, err := s.PurgeRunWithOptions(a.Run.ID, PurgeRunOptions{DeleteFiles: true})
	if err != nil || !result.Deleted || result.CleanupWarning == "" {
		t.Fatalf("missing committed pending purge: %+v %v", result, err)
	}
	stages, err := filepath.Glob(filepath.Join(root, ".run-delete-*"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("pending stages: %v %v", stages, err)
	}
	stage := stages[0]
	stagedBlocked := filepath.Join(stage, filepath.Base(dir), "blocked")
	if !strings.Contains(result.CleanupWarning, filepath.Join(stagedBlocked, "payload")) || string(migrationFile(t, filepath.Join(stage, "committed"))) != "committed\n" {
		t.Fatalf("expected committed purge with staged payload unlink failure: %+v", result)
	}
	err = MigrateStoreToSQLite(root)
	if err == nil || !strings.Contains(err.Error(), "migration deferred") || !strings.Contains(err.Error(), filepath.Base(stage)) {
		t.Fatalf("migration did not identify pending JSON stage: %v", err)
	}
	migrationMissing(t, filepath.Join(root, sqliteStoreName), filepath.Join(root, sqliteStoreMarker), filepath.Join(root, "sqlite-migration-json-backup"), dir, filepath.Join(root, a.Run.ID+".json"))
	if string(migrationFile(t, filepath.Join(stage, "committed"))) != "committed\n" || string(migrationFile(t, filepath.Join(stagedBlocked, "payload"))) != "owned by A" {
		t.Fatal("pending JSON authority or staged workdir changed")
	}
	jsonStore := migrationReopen(t, root, false)
	if _, err = jsonStore.Load(a.Run.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted JSON run: %v", err)
	}
	if _, err = jsonStore.Update(b.Run.ID, func(snap *Snapshot) error { snap.Run.Goal = "still writable"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(stagedBlocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err = MigrateStoreToSQLite(root); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		current := migrationReopen(t, root, true)
		got, e := current.Load(b.Run.ID)
		if e != nil || got.Run.Goal != "still writable" {
			t.Fatal(got.Run.Goal, e)
		}
		if _, e = current.Load(a.Run.ID); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("deleted Run resurrected", e)
		}
		migrationMissing(t, stage, dir, filepath.Join(root, a.Run.ID+".json"), filepath.Join(root, "sqlite-migration-json-backup", a.Run.ID+".json"))
	}
}

func TestSQLiteMigrationArchiveChecksImportedBytesAndMembership(t *testing.T) {
	root := t.TempDir()
	s := migrationReopen(t, root, false)
	a, err := s.Create("imported", "", "")
	if err != nil {
		t.Fatal(err)
	}
	name := a.Run.ID + ".json"
	source := filepath.Join(root, name)
	raw := append(migrationFile(t, source), ' ')
	if err = os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(root, "sqlite-migration-json-backup")
	// Same id, decoded Run, inode, length and mtime; only the original bytes differ.
	replacement := bytes.Clone(raw)
	replacement[len(replacement)-1] = '\t'
	stop := errors.New("interrupt after marker")
	err = migrateStoreToSQLite(root, func() error {
		if e := os.WriteFile(source, replacement, 0600); e != nil {
			t.Fatal(e)
		}
		if e := os.Chtimes(source, original.ModTime(), original.ModTime()); e != nil {
			t.Fatal(e)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	sqlStore := migrationReopen(t, root, true)
	// A current SQL id is not necessarily an imported id either.
	b, err := sqlStore.Create("created after migration", "", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, b.Run.ID+".json")
	foreignBytes := []byte(`{"run":{"id":"` + b.Run.ID + `","goal":"other source"}}`)
	if err = os.WriteFile(foreign, foreignBytes, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		opened := migrationReopen(t, root, true)
		got, e := opened.Load(a.Run.ID)
		if e != nil || got.Run.Goal != "imported" {
			t.Fatal(got.Run.Goal, e)
		}
		if !bytes.Equal(migrationFile(t, source), replacement) || !bytes.Equal(migrationFile(t, foreign), foreignBytes) {
			t.Fatal("unowned JSON changed")
		}
		migrationMissing(t, filepath.Join(backup, name), filepath.Join(backup, filepath.Base(foreign)))
	}
	if err = os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	migrationReopen(t, root, true)
	migrationMissing(t, source)
	if !bytes.Equal(migrationFile(t, filepath.Join(backup, name)), raw) {
		t.Fatal("lost original")
	}
	// Retired receipt: a later copy of exactly the same bytes has no pending move.
	if err = os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	migrationReopen(t, root, true)
	if !bytes.Equal(migrationFile(t, source), raw) {
		t.Fatal("retired receipt reused")
	}
}

func TestSQLiteMigrationArchiveLegacyWithoutManifestPreservesSources(t *testing.T) {
	root := t.TempDir()
	old := migrationReopen(t, root, false)
	r, err := old.Create("legacy", "", "")
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("legacy interrupted archive")
	if err = migrateStoreToSQLite(root, func() error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	marker := strings.TrimSpace(string(migrationFile(t, filepath.Join(root, sqliteStoreMarker))))
	db, err := openSQLite(filepath.Join(root, marker), false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("DROP TABLE migration_json_pending")
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	path := filepath.Join(root, r.Run.ID+".json")
	raw := migrationFile(t, path)
	s := migrationReopen(t, root, true)
	got, err := s.Load(r.Run.ID)
	if err != nil || got.Run.Goal != "legacy" {
		t.Fatal(got.Run.Goal, err)
	}
	if !bytes.Equal(raw, migrationFile(t, path)) {
		t.Fatal("legacy source changed")
	}
	migrationMissing(t, filepath.Join(root, "sqlite-migration-json-backup", filepath.Base(path)))
}
