//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"trace/internal/localtool"
)

func TestRunWorkdirExecLocalAndNativePaths(t *testing.T) {
	// Inherit the isolated regression runner's delegated cgroup configuration.
	// Native and manifest assertions execute even if exec resource setup fails.
	for _, mode := range []string{"native", "fixed-dir", "relative-entry", "legacy-entry", "exec"} {
		t.Run(mode, func(t *testing.T) {
			a, store := newTestAgent(t, successProvider{})
			fixed := t.TempDir()
			var manifest localtool.Manifest
			switch mode {
			case "fixed-dir":
				manifest = localtool.Manifest{Name: "cwd", Command: "/bin/pwd", Dir: fixed}
			case "relative-entry", "legacy-entry":
				if err := os.Mkdir(filepath.Join(fixed, "bin"), 0700); err != nil {
					t.Fatal(err)
				}
				entry := filepath.Join(fixed, "bin", "helper")
				if err := os.WriteFile(entry, []byte("#!/bin/sh\nprintf installed > same-output\npwd -P\n"), 0700); err != nil {
					t.Fatal(err)
				}
				manifest = localtool.Manifest{Name: "cwd", Command: "./bin/helper", InstallDir: fixed}
				if mode == "legacy-entry" {
					cwd, err := os.Getwd()
					if err != nil {
						t.Fatal(err)
					}
					rel, err := filepath.Rel(cwd, entry)
					if err != nil {
						t.Fatal(err)
					}
					manifest.Command = rel
					manifest.InstallDir = ""
				}
			}
			if manifest.Name != "" {
				if err := a.AddLocalTools([]localtool.Manifest{manifest}); err != nil {
					t.Fatal(err)
				}
			}
			parent, err := a.Create("cwd parent")
			if err != nil {
				t.Fatal(err)
			}
			root := parent.Run.ID
			if _, err = a.SetPlan(root, capacityTasks(1)); err != nil {
				t.Fatal(err)
			}
			childAgent, w := capacityFixtureChild(t, a, root, "0")
			for _, id := range []string{w.RunID, root} {
				owner := a
				if id == w.RunID {
					owner = childAgent
				}
				dir, err := store.workdirPath(id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("not lazy: %v", err)
				}
				if mode == "native" {
					nativeWorkdirCalls(t, owner, id)
					continue
				}
				call := ToolCall{ID: "cwd", Name: "exec", Arguments: `{"command":"pwd -P"}`}
				want := dir
				if mode != "exec" {
					call.Name = manifest.StableID()
					call.Arguments = `{}`
				}
				if mode == "fixed-dir" {
					want = fixed
				}
				if mode == "relative-entry" {
					if _, err = store.ensureRunWorkdir(id); err != nil {
						t.Fatal(err)
					}
					if err = os.Mkdir(filepath.Join(dir, "bin"), 0700); err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(filepath.Join(dir, "bin", "helper"), []byte("#!/bin/sh\nprintf run-copy > same-output\npwd -P\n"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				responsibilityPending(t, owner, id, call)
				s, err := owner.executePendingTool(context.Background(), id, call)
				if err != nil || len(s.Actions) == 0 {
					t.Fatalf("missing action: %v", err)
				}
				result := s.Actions[len(s.Actions)-1].Result
				if result == nil || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != want {
					t.Fatalf("got %+v; want cwd %q", result, want)
				}
				if mode == "relative-entry" || mode == "legacy-entry" {
					requireWorkdirContent(t, filepath.Join(dir, "same-output"), "installed")
				}
			}
			if _, err := store.ensureRunWorkdir("../inputs"); err == nil {
				t.Fatal("accepted path instead of Run ID")
			}
		})
	}
}

func nativeWorkdirCalls(t *testing.T, a *Agent, id string) {
	t.Helper()
	for _, call := range []ToolCall{
		{Name: "write", Arguments: `{"path":"report.txt","content":"start"}`},
		{Name: "edit", Arguments: `{"path":"report.txt","old_text":"start","new_text":"` + id + `"}`},
		{Name: "read", Arguments: `{"path":"report.txt"}`},
		{Name: "artifact_register", Arguments: `{"path":"report.txt"}`},
	} {
		value, err := a.builtin(context.Background(), id, call)
		if err != nil {
			t.Fatalf("%s: %v", call.Name, err)
		}
		if call.Name == "read" && value.(map[string]any)["content"] != id {
			t.Fatalf("wrong native read: %v", value)
		}
		if call.Name == "artifact_register" && value.(ArtifactRef).Hash != promptHash(id) {
			t.Fatalf("wrong registration: %v", value)
		}
	}
	dir, err := a.store.workdirPath(id)
	if err != nil {
		t.Fatal(err)
	}
	requireWorkdirContent(t, filepath.Join(dir, "report.txt"), id)
}

func TestRunWorkdirSymlinkParentMatchesOS(t *testing.T) {
	a, s := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	dir, err := s.ensureRunWorkdir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("sub/deep", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{"report": "wrong-root", "sub/report": "os-target"} {
		if err = os.WriteFile(filepath.Join(dir, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A real exec uses the same raw relative spelling, including '..'.
	call := ToolCall{ID: "path", Name: "exec", Arguments: `{"command":"cat alias/../report"}`}
	responsibilityPending(t, a, id, call)
	snap, err := a.executePendingTool(context.Background(), id, call)
	if err != nil || len(snap.Actions) != 1 || snap.Actions[0].Result == nil {
		t.Fatalf("exec: %v", err)
	}
	result := snap.Actions[0].Result
	if result.ExitCode != 0 || result.Stdout != "os-target" {
		t.Fatalf("exec: %+v", result)
	}
	for _, spelling := range []string{"alias/../report", dir + "/alias/../report"} {
		args, err := json.Marshal(map[string]string{"path": spelling})
		if err != nil {
			t.Fatal(err)
		}
		value, err := a.builtin(context.Background(), id, ToolCall{Name: "read", Arguments: string(args)})
		if err != nil {
			t.Fatal(err)
		}
		if value.(map[string]any)["content"] != "os-target" {
			t.Fatal(value)
		}
		value, err = a.builtin(context.Background(), id, ToolCall{Name: "artifact_register", Arguments: string(args)})
		if err != nil || value.(ArtifactRef).Hash != promptHash("os-target") {
			t.Fatal(value, err)
		}
	}
	for _, call := range []ToolCall{
		{Name: "edit", Arguments: `{"path":"alias/../report","old_text":"os-target","new_text":"edited"}`},
		{Name: "write", Arguments: `{"path":"alias/../new-report","content":"created"}`},
	} {
		if _, err := a.builtin(context.Background(), id, call); err != nil {
			t.Fatal(err)
		}
	}
	requireWorkdirContent(t, filepath.Join(dir, "report"), "wrong-root")
	requireWorkdirContent(t, filepath.Join(dir, "sub", "report"), "edited")
	requireWorkdirContent(t, filepath.Join(dir, "sub", "new-report"), "created")
}

func requireWorkdirContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s: got %q, want %q: %v", path, got, want, err)
	}
}

func writeWorkdirFixture(t *testing.T, store *Store, id string) string {
	t.Helper()
	dir, err := store.ensureRunWorkdir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "report"), []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunWorkdirMissingParentMatchesOS(t *testing.T) {
	a, s := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	dir, err := s.ensureRunWorkdir(id)
	if err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(dir, "report")
	if err = os.WriteFile(report, []byte("original"), 0640); err != nil {
		t.Fatal(err)
	}
	call := ToolCall{ID: "missing-parent", Name: "exec", Arguments: `{"command":"cat missing/../report"}`}
	responsibilityPending(t, a, id, call)
	snap, err := a.executePendingTool(context.Background(), id, call)
	if err != nil || len(snap.Actions) != 1 || snap.Actions[0].Result == nil {
		t.Fatal("exec result missing", err)
	}
	result := snap.Actions[0].Result
	if result.ExitCode == 0 || result.Stdout != "" || result.WorkerStatus != "failed" || !strings.Contains(result.Stderr, "missing/../report") {
		t.Fatalf("exec did not reach OS path failure: %+v", result)
	}
	for _, spelling := range []string{"missing/../report", dir + "/missing/../report", "report/../report", dir + "/report/../report"} {
		osPath := spelling
		if !filepath.IsAbs(osPath) {
			osPath = dir + "/" + osPath
		}
		if _, err = os.ReadFile(osPath); err == nil {
			t.Fatal("OS accepted invalid component path", spelling)
		}
		for _, name := range []string{"read", "artifact_register", "edit", "write"} {
			fields := map[string]string{"path": spelling}
			if name == "write" {
				fields["content"] = "wrong"
			}
			if name == "edit" {
				fields["old_text"], fields["new_text"] = "original", "wrong"
			}
			args, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.builtin(context.Background(), id, ToolCall{Name: name, Arguments: string(args)}); !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("%s did not return OS component failure for %s: %v", name, spelling, err)
			}
			requireWorkdirContent(t, report, "original")
			info, err := os.Stat(report)
			if err != nil || info.Mode().Perm() != 0640 {
				t.Fatal("report permissions changed", info, err)
			}
		}
	}
	if _, err = os.Stat(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing parent synthesized", err)
	}
}

func TestRunTemporaryFilesFollowOwnerAndPurge(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, files := range []bool{false, true} {
			for _, mode := range []string{"exec", "local", "fixed-dir"} {
				t.Run(fmt.Sprintf("%s/files=%t/%s", backend, files, mode), func(t *testing.T) {
					t.Setenv("TMPDIR", t.TempDir())
					t.Setenv("TMP", t.TempDir())
					t.Setenv("TEMP", t.TempDir())
					a, store := responsibilityAgent(t, backend, MockProvider{})
					command := `printf '%s\n' "$TMPDIR" "$TMP" "$TEMP"; python3 -c 'import os, tempfile; fd, p = tempfile.mkstemp(); os.write(fd, b"scratch"); os.close(fd); print(p)'`
					manifest := localtool.Manifest{Name: "scratch", Command: "/bin/sh", Args: []string{"-c", command}}
					if mode == "fixed-dir" {
						manifest.Dir = t.TempDir()
					}
					if mode != "exec" {
						if err := a.AddLocalTools([]localtool.Manifest{manifest}); err != nil {
							t.Fatal(err)
						}
					}
					parent, other := createTestRun(t, a), createTestRun(t, a)
					if _, err := a.SetPlan(parent, capacityTasks(1)); err != nil {
						t.Fatal(err)
					}
					_, worker := capacityFixtureChild(t, a, parent, "0")
					child := worker.RunID
					paths := map[string]string{}
					for _, id := range []string{parent, child, other} {
						arguments, err := json.Marshal(map[string]string{"command": command})
						if err != nil {
							t.Fatal(err)
						}
						call := ToolCall{ID: "scratch", Name: "exec", Arguments: string(arguments)}
						if mode != "exec" {
							call.Name, call.Arguments = manifest.StableID(), `{}`
						}
						execute := func(owner *Agent, ctx context.Context, runID string) (Snapshot, error) {
							responsibilityPending(t, owner, runID, call)
							snap, err := owner.executePendingTool(ctx, runID, call)
							if err != nil || runID != child {
								return snap, err
							}
							return store.Update(runID, func(s *Snapshot) error {
								s.Run.Status, s.Run.PauseReason = StatusPaused, "operator_pause"
								return nil
							})
						}
						var snap Snapshot
						if id == child {
							unlock, lockErr := store.AcquireRunLock(child)
							if lockErr != nil {
								t.Fatal(lockErr)
							}
							snap, err = a.runChildOperation(context.Background(), parent, worker, execute)
							unlock()
						} else {
							snap, err = execute(a, context.Background(), id)
						}
						if err != nil || len(snap.Actions) != 1 || snap.Actions[0].Result == nil {
							t.Fatalf("execute scratch: %v", err)
						}
						result := snap.Actions[0].Result
						lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
						dir, err := store.workdirPath(id)
						if err != nil {
							t.Fatal(err)
						}
						want := filepath.Join(dir, ".trace-tmp")
						if result.ExitCode != 0 || len(lines) != 4 {
							t.Fatalf("temporary file creation: %+v", result)
						}
						for _, value := range lines[:3] {
							if value != want {
								t.Fatalf("temporary environment = %q; want %q", value, want)
							}
						}
						paths[id] = lines[3]
						if filepath.Dir(lines[3]) != want {
							t.Fatalf("Python tempfile escaped Run owner: %s", lines[3])
						}
						requireWorkdirContent(t, lines[3], "scratch")
						info, err := os.Stat(want)
						if err != nil || info.Mode().Perm() != 0700 {
							t.Fatalf("temporary directory permissions: %v %v", info, err)
						}
					}
					settled, err := store.Load(child)
					if err != nil || !settled.WorkerSettlement.matches(parent, worker) || settled.WorkerSettlement.CleanupStatus != "completed" {
						t.Fatalf("worker cleanup did not settle: %+v %v", settled.WorkerSettlement, err)
					}
					if _, err := store.Update(parent, func(s *Snapshot) error {
						s.Run.Status, s.Run.PauseReason = StatusPaused, "operator_pause"
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					result, err := store.PurgeRunWithOptions(parent, PurgeRunOptions{DeleteFiles: files})
					if err != nil || !result.Permanent || result.CleanupWarning != "" {
						t.Fatalf("purge: %+v %v", result, err)
					}
					for _, id := range []string{parent, child} {
						if files {
							if _, err := os.Lstat(paths[id]); !errors.Is(err, os.ErrNotExist) {
								t.Fatalf("owned scratch survived: %s %v", paths[id], err)
							}
						} else {
							requireWorkdirContent(t, paths[id], "scratch")
						}
					}
					if files && result.WorkdirsDeleted != 2 || !files && result.WorkdirsDeleted != 0 {
						t.Fatalf("wrong cleanup receipt: %+v", result)
					}
					requireWorkdirContent(t, paths[other], "scratch")
				})
			}
		}
	}
}

func TestRunTempDirectoryRejectsExternalSymlink(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	dir, err := store.ensureRunWorkdir(id)
	if err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(dir, ".trace-tmp")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ensureRunProcessDirectories(id); err == nil {
		t.Fatal("accepted another owner's directory as Run scratch")
	}
	entries, err := os.ReadDir(external)
	if err != nil || len(entries) != 0 {
		t.Fatalf("external temporary directory changed: %v %v", entries, err)
	}
}

func TestRunTemporaryDirectoryReopenAndOperatorOverride(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	dir, temp, err := store.ensureRunProcessDirectories(id)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(temp, "before-reopen")
	if err := os.WriteFile(marker, []byte("persisted scratch"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	otherDir, otherTemp, err := reopened.ensureRunProcessDirectories(id)
	if err != nil || otherDir != dir || otherTemp != temp {
		t.Fatalf("reopened scratch owner changed: %s %s %v", otherDir, otherTemp, err)
	}
	requireWorkdirContent(t, marker, "persisted scratch")
	a, err = New(reopened, successProvider{}, "")
	if err != nil {
		t.Fatal(err)
	}
	resumed := localtool.Manifest{Name: "resumed-scratch", Command: "python3", Args: []string{"-I", "-c", "import tempfile; print(tempfile.gettempdir())"}}
	if err := a.AddLocalTools([]localtool.Manifest{resumed}); err != nil {
		t.Fatal(err)
	}
	resumedCall := ToolCall{ID: "resumed-scratch", Name: resumed.StableID(), Arguments: `{}`}
	responsibilityPending(t, a, id, resumedCall)
	snap, err := a.executePendingTool(context.Background(), id, resumedCall)
	if err != nil || len(snap.Actions) != 1 || snap.Actions[0].Result == nil {
		t.Fatalf("resumed scratch: %v", err)
	}
	if result := snap.Actions[0].Result; result.ExitCode != 0 || strings.TrimSpace(result.Stdout) != temp {
		t.Fatalf("resumed Python tempfile changed owner: %+v", result)
	}
	external := t.TempDir()
	manifest := localtool.Manifest{Name: "operator-scratch", Command: "/bin/sh", Args: []string{"-c", `printf '%s\n' "$TMPDIR" "$TMP" "$TEMP" "$OPERATOR_VALUE"`}, Env: map[string]string{"TMPDIR": external, "TMP": external, "TEMP": external, "OPERATOR_VALUE": "preserved"}}
	if err := a.AddLocalTools([]localtool.Manifest{manifest}); err != nil {
		t.Fatal(err)
	}
	call := ToolCall{ID: "operator-scratch", Name: manifest.StableID(), Arguments: `{}`}
	responsibilityPending(t, a, id, call)
	snap, err = a.executePendingTool(context.Background(), id, call)
	if err != nil || len(snap.Actions) != 2 || snap.Actions[1].Result == nil {
		t.Fatalf("operator scratch: %v", err)
	}
	result := snap.Actions[1].Result
	if result.ExitCode != 0 || result.Stdout != external+"\n"+external+"\n"+external+"\npreserved\n" {
		t.Fatalf("operator environment overwritten: %+v", result)
	}
	if manifest.Env["TMPDIR"] != external {
		t.Fatal("manifest configuration mutated")
	}
}
