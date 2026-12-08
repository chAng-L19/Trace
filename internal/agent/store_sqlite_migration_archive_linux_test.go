package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSQLiteMigrationArchiveNeverWaitsForFIFO(t *testing.T) {
	// An old reader blocked in open(2) cannot be canceled by a Go context.
	// Bound the child process, without ever opening the FIFO's write end.
	const child = "TRACE_TEST_ARCHIVE_FIFO_CHILD"
	if os.Getenv(child) != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSQLiteMigrationArchiveNeverWaitsForFIFO$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child: %v (deadline: %v)\n%s", err, ctx.Err(), out)
		}
		t.Logf("FIFO child:\n%s", out)
		return
	}
	for _, mode := range []string{"explicit", "recover"} {
		for _, kind := range []string{"fifo", "link"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				root := t.TempDir()
				s := migrationReopen(t, root, false)
				a, err := s.Create("A", "", "")
				if err != nil {
					t.Fatal(err)
				}
				b, err := s.Create("B", "", "")
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, a.Run.ID+".json")
				if mode == "recover" {
					stop := errors.New("after marker")
					if err = migrateStoreToSQLite(root, func() error { return stop }); !errors.Is(err, stop) {
						t.Fatal(err)
					}
				}
				if err = os.Remove(path); err != nil {
					t.Fatal(err)
				}
				fifo := path
				if kind == "link" {
					fifo = filepath.Join(root, "pipe")
					if err = os.Symlink(fifo, path); err != nil {
						t.Fatal(err)
					}
				}
				if err = syscall.Mkfifo(fifo, 0600); err != nil {
					t.Fatal(err)
				}
				if mode == "explicit" {
					if err = MigrateStoreToSQLite(root); err == nil {
						t.Fatal("nonregular JSON accepted")
					}
					migrationMissing(t, filepath.Join(root, sqliteStoreMarker), filepath.Join(root, sqliteStoreName))
				} else {
					s = migrationReopen(t, root, true)
					if _, err = s.Load(a.Run.ID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err = s.Update(b.Run.ID, func(snap *Snapshot) error { snap.Run.Goal = "unblocked"; return nil }); err != nil {
					t.Fatal(err)
				}
				got, err := s.Load(b.Run.ID)
				if err != nil || got.Run.Goal != "unblocked" {
					t.Fatal(got.Run.Goal, err)
				}
				info, err := os.Lstat(fifo)
				if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
					t.Fatal("FIFO changed", err)
				}
				migrationMissing(t, filepath.Join(root, "sqlite-migration-json-backup", filepath.Base(path)))
			})
		}
	}
}
