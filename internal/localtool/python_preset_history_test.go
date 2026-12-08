package localtool

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPythonPresetPublishedHistoryAndCustomBoundaries(t *testing.T) {
	raw, err := os.ReadFile("testdata/builtin-python-c920064.json")
	if err != nil {
		t.Fatal(err)
	}
	var saved Manifest
	if err = json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Args[1] == helperSource || !publishedPythonPreset(saved) {
		t.Fatal("actual c920064 stock strings source not recognized")
	}
	// The saved source already contains CRLF. Normalize before constructing a
	// checkout variant, otherwise replacing LF produces CRCRLF inside it.
	lf := strings.ReplaceAll(saved.Args[1], "\r\n", "\n")
	for _, checkout := range []struct {
		name, source string
	}{
		{"saved", saved.Args[1]},
		{"lf", lf},
		{"crlf", strings.ReplaceAll(lf, "\n", "\r\n")},
	} {
		t.Run(checkout.name, func(t *testing.T) {
			if strings.Contains(checkout.source, "\r\r\n") || strings.ReplaceAll(checkout.source, "\r\n", "\n") != lf {
				t.Fatal("checkout fixture changed source beyond line endings")
			}
			stock := saved
			stock.Args = append([]string(nil), saved.Args...)
			stock.Args[1] = checkout.source
			if !publishedPythonPreset(stock) {
				t.Fatal("stock fingerprint depends on checkout newlines")
			}
			stock.Env = map[string]string{"OPERATOR_VALUE": "preserved"}
			stock.InstallDir = t.TempDir()
			stock.Dir = t.TempDir()
			stock.LocalPath = stock.InstallDir
			stock.Disabled = true
			stock.TimeoutSeconds = 17
			stock.CancelGraceSeconds = 3
			if !publishedPythonPreset(stock) {
				t.Fatal("stock fingerprint depends on operator fields")
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*Manifest)
	}{
		{"source", func(m *Manifest) { m.Args[1] += "\n# custom source" }},
		{"doubled-carriage-return", func(m *Manifest) { m.Args[1] = strings.ReplaceAll(lf, "\n", "\r\r\n") }},
		{"name", func(m *Manifest) { m.Name = "custom-strings" }},
		{"entry", func(m *Manifest) { m.Args[2] = "analysis" }},
		{"argv", func(m *Manifest) { m.Args = append(m.Args, "custom") }},
		{"description", func(m *Manifest) { m.Description += " custom" }},
		{"schema", func(m *Manifest) { m.InputSchema = json.RawMessage(`{}`) }},
		{"mode", func(m *Manifest) { m.Mode = ModeArgv }},
		{"script", func(m *Manifest) { m.Script = "custom.py" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			custom := saved
			custom.Args = append([]string(nil), saved.Args...)
			test.change(&custom)
			if publishedPythonPreset(custom) {
				t.Fatal("custom entry recognized as a stock adapter")
			}
			// Unknown code must not launch the interpreter or rewrite its argv.
			custom.Command = "trace-nonexistent-custom-interpreter"
			prepared, err := custom.Prepare()
			if err != nil || !reflect.DeepEqual(prepared.Args, custom.Args) {
				t.Fatal("custom adapter rewritten", err)
			}
		})
	}
}
