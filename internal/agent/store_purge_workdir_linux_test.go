//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPurgeWorkdirScope(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, files := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/files=%t", backend, files), func(t *testing.T) {
				a, s := responsibilityAgent(t, backend, MockProvider{})
				input, err := s.PutInputAttachment("shared.txt", bytes.NewBufferString("shared upload"))
				if err != nil {
					t.Fatal(err)
				}
				parent, err := a.Create("remove A", input)
				if err != nil {
					t.Fatal(err)
				}
				root, child, other := parent.Run.ID, createTestRun(t, a), createTestRun(t, a)
				if _, err = s.Update(child, func(snap *Snapshot) error { snap.Run.ParentRunID = root; snap.Run.ParentTaskID = "child"; return nil }); err != nil {
					t.Fatal(err)
				}
				rd, cd, bd := writeWorkdirFixture(t, s, root), writeWorkdirFixture(t, s, child), writeWorkdirFixture(t, s, other)
				if err = os.Symlink(bd, filepath.Join(cd, "neighbor")); err != nil {
					t.Fatal(err)
				}
				legacy := filepath.Join(t.TempDir(), "report")
				if err = os.WriteFile(legacy, []byte("shared old output"), 0600); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(legacy, filepath.Join(rd, "legacy")); err != nil {
					t.Fatal(err)
				}
				var result EvidenceDeleteResult
				if files {
					result, err = s.PurgeRunWithOptions(root, PurgeRunOptions{DeleteFiles: true})
				} else {
					result, err = s.PurgeRun(root)
				}
				if err != nil || !result.Permanent || result.CleanupWarning != "" || len(result.RunIDs) != 2 {
					t.Fatal(result, err)
				}
				for _, pair := range [][2]string{{root, rd}, {child, cd}} {
					if files {
						if _, err = os.Lstat(pair[1]); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("not removed", pair, err)
						}
					} else {
						requireWorkdirContent(t, filepath.Join(pair[1], "report"), pair[0])
					}
				}
				if (files && result.WorkdirsDeleted != 2) || (!files && result.WorkdirsDeleted != 0) {
					t.Fatal(result)
				}
				requireWorkdirContent(t, filepath.Join(bd, "report"), other)
				requireWorkdirContent(t, legacy, "shared old output")
				requireWorkdirContent(t, filepath.Join(s.root, "artifacts", input.Hash), "shared upload")
				if ref, err := s.InputAttachment(input.ID); err != nil || ref.Hash != input.Hash {
					t.Fatal(ref, err)
				}
			})
		}
	}
}

func TestPurgeWorkdirRejectsRootSymlink(t *testing.T) {
	a, s := newTestAgent(t, MockProvider{})
	id, other := createTestRun(t, a), createTestRun(t, a)
	bd := writeWorkdirFixture(t, s, other)
	path, err := s.workdirPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(bd, path); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ensureRunWorkdir(id); err == nil {
		t.Fatal("followed workdir root link")
	}
	if result, err := s.PurgeRunWithOptions(id, PurgeRunOptions{DeleteFiles: true}); err == nil || result.Deleted {
		t.Fatal(result, err)
	}
	if _, err = s.Load(id); err != nil {
		t.Fatal(err)
	}
	requireWorkdirContent(t, filepath.Join(bd, "report"), other)
}

func TestPurgeWorkdirSQLCommitFailureRestores(t *testing.T) {
	a, s := responsibilityAgent(t, "sqlite", MockProvider{})
	id := createTestRun(t, a)
	dir := writeWorkdirFixture(t, s, id)
	db, err := s.sqliteDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER fail_test_purge BEFORE DELETE ON runs BEGIN SELECT RAISE(ABORT, 'commit fixture'); END`); err != nil {
		t.Fatal(err)
	}
	result, err := s.PurgeRunWithOptions(id, PurgeRunOptions{DeleteFiles: true})
	if err == nil || !strings.Contains(err.Error(), "commit fixture") || result.Deleted {
		t.Fatal(result, err)
	}
	requireWorkdirContent(t, filepath.Join(dir, "report"), id)
	if _, err = s.Load(id); err != nil {
		t.Fatal(err)
	}
	if stages, err := filepath.Glob(filepath.Join(s.root, ".run-delete-*")); err != nil || len(stages) != 0 {
		t.Fatal(stages, err)
	}
}

// Construct a stopped process's on-disk state on either side of the actual
// backend commit. Recovery must use that authority, not directory existence.
func TestPurgeWorkdirRecovery(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/committed=%t", backend, committed), func(t *testing.T) {
				a, s := responsibilityAgent(t, backend, MockProvider{})
				id := createTestRun(t, a)
				dir := writeWorkdirFixture(t, s, id)
				stage, err := os.MkdirTemp(s.root, ".run-delete-")
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Rename(dir, filepath.Join(stage, filepath.Base(dir))); err != nil {
					t.Fatal(err)
				}
				if backend == "json" {
					if err = os.Rename(filepath.Join(s.root, id+".json"), filepath.Join(stage, "run-"+id+".json")); err != nil {
						t.Fatal(err)
					}
					if committed {
						err = commitRunPurge(stage)
					}
				} else if committed {
					err = s.sqliteCommitPurge(stage, []string{id})
				}
				if err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(s.root)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				_, err = reopened.Load(id)
				if committed {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatal("history restored", err)
					}
					if _, err = os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("directory restored", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					requireWorkdirContent(t, filepath.Join(dir, "report"), id)
				}
				if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("stage not settled", err)
				}
			})
		}
	}
}

func TestPurgeWorkdirMountBoundary(t *testing.T) {
	// Read-only check of a real mount boundary, also suitable for unprivileged CI.
	root, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	dir, err := openWorkdirAt(root, "proc")
	if err == nil {
		dir.Close()
		t.Fatal("crossed /proc mount")
	}
	if !errors.Is(err, unix.EXDEV) {
		t.Fatal(err)
	}
}

// Run only in a private mount namespace (see handoff). A bind mount has the
// same device ID as its source; device-number-only protection fails this test.
func TestPurgeWorkdirBindMount(t *testing.T) {
	if os.Getenv("TRACE_TEST_PRIVATE_BIND_MOUNT") != "1" {
		t.Skip("requires isolated mount namespace")
	}
	a, s := newTestAgent(t, MockProvider{})
	id, other := createTestRun(t, a), createTestRun(t, a)
	dir, bd := writeWorkdirFixture(t, s, id), writeWorkdirFixture(t, s, other)
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(bd, mount, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Unmount(mount, 0); err != nil {
			t.Error(err)
		}
	}()
	result, err := s.PurgeRunWithOptions(id, PurgeRunOptions{DeleteFiles: true})
	if !errors.Is(err, unix.EXDEV) || result.Deleted {
		t.Fatal(result, err)
	}
	requireWorkdirContent(t, filepath.Join(bd, "report"), other)
	requireWorkdirContent(t, filepath.Join(dir, "report"), id)
	if _, err := s.Load(id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeWorkdirCommittedCleanupRetry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission fault requires an unprivileged service user")
	}
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, s := responsibilityAgent(t, backend, MockProvider{})
			id, other := createTestRun(t, a), createTestRun(t, a)
			dir := writeWorkdirFixture(t, s, id)
			blocked := filepath.Join(dir, "blocked")
			if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, "report"), filepath.Join(blocked, "report")); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				paths, err := filepath.Glob(filepath.Join(s.root, ".run-delete-*", filepath.Base(dir), "blocked"))
				if err != nil {
					t.Error(err)
				}
				for _, path := range append(paths, blocked) {
					if err := os.Chmod(path, 0700); err != nil && !os.IsNotExist(err) {
						t.Error(err)
					}
				}
			})
			// Keep the moved directory writable for rename's parent update. The
			// nested directory allows preflight reads but denies post-commit unlink.
			if err := os.Chmod(blocked, 0500); err != nil {
				t.Fatal(err)
			}
			result, err := s.PurgeRunWithOptions(id, PurgeRunOptions{DeleteFiles: true})
			if err != nil || !result.Deleted || result.CleanupWarning == "" || result.WorkdirsDeleted != 0 {
				t.Fatal(result, err)
			}
			stages, err := filepath.Glob(filepath.Join(s.root, ".run-delete-*"))
			if err != nil || len(stages) != 1 {
				t.Fatal(stages, err)
			}
			stage := stages[0]
			staged := filepath.Join(stage, filepath.Base(dir), "blocked")
			if !strings.Contains(result.CleanupWarning, "unlink workdir entry") || !strings.Contains(result.CleanupWarning, filepath.Join(staged, "report")) {
				t.Fatal("fault did not reach post-commit payload unlink", result.CleanupWarning)
			}
			requireWorkdirContent(t, filepath.Join(staged, "report"), id)
			reopened, err := NewStore(s.root)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if _, err = reopened.Load(id); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("committed run visible", err)
			}
			if _, err = reopened.Load(other); err != nil {
				t.Fatal("unrelated run inaccessible", err)
			}
			if backend == "json" {
				requireWorkdirContent(t, filepath.Join(stage, "committed"), "committed\n")
			} else {
				if committed, err := reopened.sqlitePurgeCommitted(stage); err != nil || !committed {
					t.Fatal("receipt lost before cleanup", committed, err)
				}
			}
			if err = os.Chmod(staged, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err = reopened.Load(other); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cleanup not retried", err)
			}
			if backend == "sqlite" {
				if committed, err := reopened.sqlitePurgeCommitted(stage); err != nil || committed {
					t.Fatal("receipt not retired", committed, err)
				}
			}
			again, err := NewStore(s.root)
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			if _, err = again.Load(id); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("deleted run returned on second reopen", err)
			}
			if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("deleted workdir restored", err)
			}
		})
	}
}

func TestPurgeWorkdirOldSQLiteReceiptNameReuse(t *testing.T) {
	a, s := responsibilityAgent(t, "sqlite", MockProvider{})
	id := createTestRun(t, a)
	dir := writeWorkdirFixture(t, s, id)
	ref, err := s.PutArtifact("file", []byte("retained until commit"))
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(s.root, ".run-delete-reused")
	db, err := s.sqliteDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO purge_commits(stage) VALUES(?)", filepath.Base(stage)); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.admitRunPurgeStage(stage); err != nil || ok {
		t.Fatal("reused receipt admitted", ok, err)
	}
	if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected empty stage not retired", err)
	}
	// Reuse the exact basename after retirement. Crash before the new commit.
	if err = os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.admitRunPurgeStage(stage); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = os.Rename(dir, filepath.Join(stage, filepath.Base(dir))); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(s.root, "artifacts", ref.Hash), filepath.Join(stage, "cas-"+ref.Hash)); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(s.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err = reopened.Load(id); err != nil {
		t.Fatal("uncommitted run lost", err)
	}
	requireWorkdirContent(t, filepath.Join(dir, "report"), id)
	requireWorkdirContent(t, filepath.Join(s.root, "artifacts", ref.Hash), "retained until commit")
	if _, err = os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stage not restored", err)
	}
}
