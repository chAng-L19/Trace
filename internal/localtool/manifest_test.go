package localtool

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"trace/internal/worker"
)

func TestLocalToolFixture(t *testing.T) {
	if os.Getenv("TRACE_LOCAL_FIXTURE") == "" {
		return
	}
	stdin, _ := io.ReadAll(os.Stdin)
	dir, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": os.Args[3:], "stdin": string(stdin), "cwd": dir, "env": os.Getenv("TRACE_LOCAL_FIXTURE"), "session": os.Getenv("TRACE_BROWSER_RUN_ID")})
	os.Exit(0)
}

func TestManifestRunsExactArgvAndStdio(t *testing.T) {
	binary, _ := os.Executable()
	for _, mode := range []Mode{ModeArgv, ModeStdio} {
		t.Run(string(mode), func(t *testing.T) {
			m := Manifest{Name: "fixture", Command: binary, Args: []string{"-test.run=^TestLocalToolFixture$", "--", "{{value}}", "{{list...}}", "{{number}}", "{{flag}}"}, Mode: mode, Dir: t.TempDir(), Env: map[string]string{"TRACE_LOCAL_FIXTURE": "set"}}
			arguments := json.RawMessage(`{"value":"space & $(literal) ; text","list":["one","two words"],"number":3,"flag":true}`)
			result, err := m.Execute(context.Background(), "run", "call", arguments)
			if err != nil || result.Status != worker.StatusCompleted || result.RunID != "run" || result.CallID != "call" {
				t.Fatalf("execute: %+v %v", result, err)
			}
			var observed struct {
				Args            []string
				Stdin, Cwd, Env string
			}
			if err := json.Unmarshal([]byte(result.Stdout), &observed); err != nil {
				t.Fatal(err)
			}
			want := []string{"space & $(literal) ; text", "one", "two words", "3", "true"}
			if !reflect.DeepEqual(observed.Args, want) || observed.Cwd != m.Dir || observed.Env != "set" {
				t.Fatalf("observed: %+v", observed)
			}
			if (mode == ModeStdio && observed.Stdin != string(arguments)+"\n") || (mode == ModeArgv && observed.Stdin != "") {
				t.Fatalf("stdin: %q", observed.Stdin)
			}
		})
	}
}

func TestManifestInvocationPreservesNumberTokens(t *testing.T) {
	for _, tc := range []struct {
		name, placeholder, arguments string
		want                         []string
	}{
		{"scalar", "{{n}}", `{"n":1e400}`, []string{"fixture", "1e400"}},
		{"spread", "{{n...}}", `{"n":[1e400,-1.2300E+004,9007199254740993]}`, []string{"fixture", "1e400", "-1.2300E+004", "9007199254740993"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Manifest{Name: "fixture", Command: "fixture", Args: []string{tc.placeholder}}
			command, _, err := m.Invocation(json.RawMessage(tc.arguments))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(command, tc.want) {
				t.Fatalf("argv = %q, want %q", command, tc.want)
			}
		})
	}
}

func TestManifestInvalidInvocation(t *testing.T) {
	m := Manifest{Name: "test", Command: "not-started", Args: []string{"{{value}}"}}
	for _, arguments := range []string{"null", "[]", "bad", `{}`, `{"value":{}}`, `{"value":null}`, `{"value":[]}`} {
		if _, _, err := m.Invocation(json.RawMessage(arguments)); err == nil {
			t.Fatalf("accepted %s", arguments)
		}
	}
	m.Args = []string{"{{value...}}"}
	for _, arguments := range []string{`{"value":3}`, `{"value":null}`, `{"value":[{}]}`} {
		if _, _, err := m.Invocation(json.RawMessage(arguments)); err == nil {
			t.Fatalf("accepted spread %s", arguments)
		}
	}
	m.Args = []string{"{{arguments}}"}
	command, _, err := m.Invocation(json.RawMessage(`{"value":"ok"}`))
	if err != nil || !strings.Contains(command[1], `"value"`) {
		t.Fatal(command, err)
	}
}

func TestManifestCancelGraceIsOptIn(t *testing.T) {
	m := Manifest{Name: "grace", Command: "fixture"}
	for _, seconds := range []int{0, 15} {
		m.CancelGraceSeconds = seconds
		request, err := m.Request("run", "call", json.RawMessage(`{}`))
		if err != nil || request.CancelGraceSeconds != seconds {
			t.Fatalf("grace propagation: %+v, %v", request, err)
		}
	}
	m.CancelGraceSeconds = -1
	if err := m.Validate(); err == nil {
		t.Fatal("negative cancellation grace accepted")
	}
}

func TestManifestTimeoutRejectsDurationOverflow(t *testing.T) {
	// These boundary values require a 64-bit int, as on the deployment server.
	maximum := int64((1<<63 - 1) / time.Second)
	if int64(int(maximum+1)) != maximum+1 {
		t.Skip("timeout overflow boundary exceeds this platform's int")
	}
	m := Manifest{Name: "timeout", Command: "not-started", TimeoutSeconds: int(maximum)}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	m.TimeoutSeconds++
	if _, err := m.Request("run", "call", json.RawMessage(`{}`)); err == nil {
		t.Fatal("overflowing positive timeout accepted before execution")
	}
}

// The child receives actual fixture values through its environment, not an argv
// substitution or a copied credential in the serialized tool call.
func TestTaskCredentialEnvChild(t *testing.T) {
	if os.Getenv("TRACE_FIXTURE_ENV_CHILD") != "1" {
		return
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil || os.Getenv("TRACE_FIXTURE_HOST_TOKEN") != "host-value-42" || os.Getenv("TRACE_FIXTURE_TOOL_TOKEN") != "tool-value-37" || strings.Contains(string(input), "value-") || strings.Contains(strings.Join(os.Args, " "), "value-") {
		os.Exit(1)
	}
	_, err = io.WriteString(os.Stdout, "ok")
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestTaskCredentialsReachToolOnlyThroughEnv(t *testing.T) {
	t.Setenv("TRACE_FIXTURE_HOST_TOKEN", "host-value-42")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{Name: "fixture", Mode: ModeStdio, Command: binary, Args: []string{"-test.run=^TestTaskCredentialEnvChild$"}, Env: map[string]string{"TRACE_FIXTURE_ENV_CHILD": "1", "TRACE_FIXTURE_TOOL_TOKEN": "tool-value-37"}}
	r, err := m.Execute(context.Background(), "run", "call", json.RawMessage(`{}`))
	if err != nil || r.Status != worker.StatusCompleted || r.Stdout != "ok" {
		t.Fatalf("environment-only access failed: status=%s err=%v", r.Status, err)
	}
}

func TestManifestPrepareFreezesInstallEntry(t *testing.T) {
	base := t.TempDir()
	m := Manifest{Name: "entry", Command: "./bin/helper", InstallDir: base}
	prepared, err := m.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Command != filepath.Join(base, "bin", "helper") || prepared.Dir != "" || m.Command != "./bin/helper" {
		t.Fatal(m, prepared)
	}
	prepared.Dir = t.TempDir()
	r, err := prepared.Request("A", "call", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Command[0] != filepath.Join(base, "bin", "helper") || r.Dir != prepared.Dir {
		t.Fatal(r)
	}
	legacy := Manifest{Name: "legacy", Command: "./helper", Dir: base}
	bound, err := legacy.Prepare()
	if err != nil || bound.Command != filepath.Join(base, "helper") || bound.Dir != base {
		t.Fatal(bound, err)
	}
	service, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	legacy.Dir = ""
	bound, err = legacy.Prepare()
	if err != nil || bound.Command != filepath.Join(service, "helper") {
		t.Fatal(bound, err)
	}
}

func TestManifestExampleScriptUsesInstallEntryAndRunData(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	python, _, _, detail := discoverPython(ctx)
	if python == "" {
		t.Fatal("Python runtime required for script entrypoint regression: " + detail)
	}
	data, err := os.ReadFile("../../examples/local-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples []Manifest
	if err = json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	var original Manifest
	for _, m := range examples {
		if m.Name == "file_metadata" {
			original = m
		}
	}
	if original.Script != "examples/file_metadata.py" {
		t.Fatal("example lacks explicit script entry", original)
	}
	original.Command = python
	original.InstallDir, err = filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := original.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	again, err := prepared.Prepare()
	if err != nil || !reflect.DeepEqual(prepared, again) {
		t.Fatal("script binding not idempotent", err)
	}
	for _, shadow := range []bool{false, true} {
		dir := t.TempDir()
		if shadow {
			if err = os.Mkdir(filepath.Join(dir, "examples"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, original.Script), []byte("raise RuntimeError('run script selected')\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		text := "run-only-input"
		if shadow {
			text = "other-run-only-input"
		}
		input := filepath.Join(dir, "input")
		if err = os.WriteFile(input, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		request, err := prepared.Request("script-run", "call", json.RawMessage(`{"path":"input"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Dir = dir
		if len(request.Command) != 2 || request.Command[1] != filepath.Join(original.InstallDir, original.Script) {
			t.Fatal(request.Command)
		}
		result, err := worker.Run(ctx, request)
		if err != nil || result.ExitCode == nil || *result.ExitCode != 0 {
			t.Fatal(result, err)
		}
		var out struct {
			Path  string `json:"path"`
			Bytes int    `json:"bytes"`
		}
		if err = json.Unmarshal([]byte(result.Stdout), &out); err != nil || out.Path != input || out.Bytes != len(text) {
			t.Fatal(result.Stdout, err)
		}
	}
	if original.Script != "examples/file_metadata.py" || len(original.Args) != 0 {
		t.Fatal("example manifest mutated")
	}
}
