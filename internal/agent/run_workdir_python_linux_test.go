//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"trace/internal/localtool"
)

func TestRunWorkdirSavedPythonPresetReopen(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		t.Fatal("Python runtime required for saved preset regression", err)
	}
	raw, err := os.ReadFile("../localtool/testdata/builtin-python-c920064.json")
	if err != nil {
		t.Fatal(err)
	}
	var stock localtool.Manifest
	if err = json.Unmarshal(raw, &stock); err != nil {
		t.Fatal(err)
	}
	stock.Command = python
	stock.InstallDir = t.TempDir()
	stock.Env["OPERATOR_VALUE"] = "preserved"
	savedSource := stock.Args[1]
	raw, err = json.Marshal([]localtool.Manifest{stock})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "saved-local-tools.json")
	if err = os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", "")
	root := t.TempDir()
	dirs := map[string]string{}
	for _, label := range []string{"A", "B"} {
		t.Run(label, func(t *testing.T) {
			s, err := NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			}()
			a, err := New(s, successProvider{}, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			var saved []localtool.Manifest
			if err = json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			if err = a.AddLocalTools(saved); err != nil {
				t.Fatal(err)
			}
			tool, ok := a.Registry().Lookup(stock.StableID())
			if !ok || tool.Local == nil {
				t.Fatal("saved tool not registered")
			}
			bound := tool.Local
			if bound.InstallDir != stock.InstallDir || bound.Dir != "" || bound.Env["OPERATOR_VALUE"] != "preserved" || len(bound.Args) != 4 || bound.Args[0] != "-I" || !strings.Contains(bound.Args[2], "sys.path[:]=") {
				t.Fatalf("saved installation or isolation drifted: %+v", bound)
			}
			if saved[0].Args[1] != savedSource {
				t.Fatal("registration rewrote the saved manifest")
			}
			id := createTestRun(t, a)
			dir, err := s.ensureRunWorkdir(id)
			if err != nil {
				t.Fatal(err)
			}
			dirs[label] = dir
			for _, name := range []string{"json.py", "pathlib.py", "sitecustomize.py", "ast.py"} {
				if err = os.WriteFile(filepath.Join(dir, name), []byte("raise RuntimeError('Run module selected')\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args, err := json.Marshal(map[string]string{"path": "same-input", "content": "fixture-" + label})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.builtin(context.Background(), id, ToolCall{Name: "write", Arguments: string(args)}); err != nil {
				t.Fatal(err)
			}
			call := ToolCall{ID: "saved-python", Name: stock.StableID(), Arguments: `{"path":"same-input"}`}
			responsibilityPending(t, a, id, call)
			snap, err := a.executePendingTool(context.Background(), id, call)
			if err != nil || len(snap.Actions) == 0 {
				t.Fatal("saved Python action missing", err)
			}
			result := snap.Actions[len(snap.Actions)-1].Result
			if result == nil || result.ExitCode != 0 || !strings.Contains(result.Stdout, "fixture-"+label) {
				t.Fatalf("saved Python did not use installed imports and Run data: %+v", result)
			}
		})
	}
	if dirs["A"] == dirs["B"] {
		t.Fatal("Runs shared the same data directory")
	}
	for label, dir := range dirs {
		requireWorkdirContent(t, filepath.Join(dir, "same-input"), "fixture-"+label)
	}
	entries, err := os.ReadDir(stock.InstallDir)
	if err != nil || len(entries) != 0 {
		t.Fatal("Run data written into installation directory", entries, err)
	}
	persisted, err := os.ReadFile(config)
	if err != nil || string(persisted) != string(raw) {
		t.Fatal("saved config rewritten", err)
	}
}
