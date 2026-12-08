package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRecordedCompatRejectsSpecialFiles(t *testing.T) {
	// Killing a child can unwind an old blocking open(2) without introducing a FIFO writer.
	const child = "TRACE_TEST_RECORDED_SPECIAL_CHILD"
	if os.Getenv(child) != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecordedCompatRejectsSpecialFiles$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1", "TMPDIR="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child: %v (deadline: %v)\n%s", err, ctx.Err(), out)
		}
		t.Logf("%s", out)
		return
	}
	for _, entry := range []string{"fifo", "link-to-fifo", "link-to-file"} {
		for _, api := range []string{"snapshot", "timeline"} {
			t.Run(entry+"/"+api, func(t *testing.T) {
				s, id := optimisticFixture(t)
				b, err := s.Create("B", "", "")
				if err != nil {
					t.Fatal(err)
				}
				other := migrationReopen(t, s.root, false)
				path := filepath.Join(s.root, id+".json")
				original := filepath.Join(s.root, "original-A")
				if err = os.Rename(path, original); err != nil {
					t.Fatal(err)
				}
				switch entry {
				case "fifo":
					err = syscall.Mkfifo(path, 0600)
				case "link-to-fifo":
					pipe := filepath.Join(s.root, "pipe")
					if err = syscall.Mkfifo(pipe, 0600); err != nil {
						t.Fatal(err)
					}
					err = os.Symlink(pipe, path)
				case "link-to-file":
					err = os.Symlink(original, path)
				}
				if err != nil {
					t.Fatal(err)
				}
				before, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				s.beforeRecordedRead = func(string) { t.Fatal("non-regular entry reached snapshot decoder") }
				if api == "snapshot" {
					_, err = s.RecordedSnapshot(context.Background(), id, 1)
				} else {
					_, _, err = s.TimelineEvents(context.Background(), id, 1)
				}
				if err == nil {
					t.Fatal("non-regular entry accepted")
				}
				after, err := os.Lstat(path)
				if err != nil || !os.SameFile(before, after) {
					t.Fatal("recorded read replaced the entry", err)
				}
				_, err = other.Update(b.Run.ID, func(snap *Snapshot) error { snap.Run.Goal = "updated B"; return nil })
				if err != nil {
					t.Fatal(err)
				}
				got, err := s.Load(b.Run.ID)
				if err != nil || got.Run.Goal != "updated B" {
					t.Fatal("unrelated write not visible", got.Run.Goal, err)
				}
			})
		}
	}
}
