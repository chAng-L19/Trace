package localtool

import (
	"encoding/json"
	"testing"
)

func TestRefreshBuiltinHTTP(t *testing.T) {
	for _, spec := range pythonPresets {
		if spec.module != "curl_cffi" {
			continue
		}
		saved := Manifest{Name: spec.name, Command: "/fixture/python3", Mode: ModeStdio,
			Args: []string{"-c", helperSource, spec.name}, Description: spec.description, InputSchema: json.RawMessage(spec.schema),
			GitHubURL: "https://github.com/lexiforest/curl_cffi", Env: map[string]string{"TASK_TOKEN": "fixture-token"}}
		next := saved
		next.Env = nil
		next.Description += " (fixture replacement)"
		for _, change := range []func(*Manifest){
			func(m *Manifest) { m.Disabled = true },
			func(m *Manifest) { m.Command = "/custom/python3" },
			func(m *Manifest) { m.Args = []string{"-c", helperSource + "# custom", spec.name} },
			func(m *Manifest) { m.Description += " custom" },
			func(m *Manifest) { m.InputSchema = json.RawMessage(`{}`) },
		} {
			custom := saved
			change(&custom)
			if RefreshBuiltinHTTP(&custom, next) {
				t.Fatalf("%s: customized or disabled manifest refreshed", spec.name)
			}
		}
		if !RefreshBuiltinHTTP(&saved, next) || saved.Env["TASK_TOKEN"] != "fixture-token" || saved.Description != next.Description || RefreshBuiltinHTTP(&saved, next) {
			t.Fatalf("%s: stock upgrade lost operator environment or was not idempotent", spec.name)
		}
	}
}
