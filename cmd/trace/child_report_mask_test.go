package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trace/internal/agent"
)

// Simulate reopening a store with an already issued parent receipt and no K1
// in configuration. Exercise both CLI destinations, not just Store.Report.
func TestCLIChildCurrentConsumesParentMask(t *testing.T) {
	isolateServiceConfigEnv(t)
	root := os.Getenv("TRACE_DATA_DIR")
	cfg := filepath.Join(root, "fixture-config.json")
	t.Setenv("TRACE_CONFIG_FILE", cfg)
	if err := os.WriteFile(cfg, []byte(`{"provider":{"api_key":"replacement-fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	parent, err := st.Create("parent", "sys", "hash")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "retired-cli-marker"
	const hint = "child display hint: "
	goal := hint + secret
	child, err := st.Create(goal, "sys", "hash")
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Update(child.Run.ID, func(s *agent.Snapshot) error {
		s.Run.ParentRunID = parent.Run.ID
		s.Run.ParentTaskID = "task"
		s.Run.ReportPolicy = "on_request"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Update(parent.Run.ID, func(s *agent.Snapshot) error {
		// Historical source no longer available; only its full-field pin survives.
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte("earlier source")))
		r := agent.ChildReport{ParentRunID: parent.Run.ID, SourceRunID: child.Run.ID, SourceHash: hash, TaskID: "task", ReportPath: "/api/runs/" + child.Run.ID + "/export?format=report&source_hash=" + hash + "&view_sha256=" + fmt.Sprintf("%x", sha256.Sum256([]byte("earlier view"))), ReportMask: [][2]int{{90, 90 + len(secret)}}, ReportFieldMasks: map[string][][2]int{fmt.Sprintf("source:%x", sha256.Sum256([]byte(goal))): {{len(hint), len(goal)}}}}
		s.ChildReports = []agent.ChildReport{r}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stdout := func() (string, error) {
		f, err := os.CreateTemp(t.TempDir(), "stdout")
		if err != nil {
			t.Fatal(err)
		}
		orig := os.Stdout
		os.Stdout = f
		defer func() { os.Stdout = orig }()
		callErr := run([]string{"report", child.Run.ID})
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b), callErr
	}
	text, err := stdout()
	if err != nil || strings.Contains(text, secret) || !strings.Contains(text, hint+"[redacted]") {
		t.Fatalf("unsafe CLI stdout: %v", err)
	}
	dest := filepath.Join(root, "child.md")
	if err := run([]string{"report", child.Run.ID, dest}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != text {
		t.Fatal("file differs from verified stdout")
	}
	_, err = st.Update(parent.Run.ID, func(s *agent.Snapshot) error { s.ChildReports[0].ReportFieldMasks = nil; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if b, err := stdout(); err == nil || b != "" {
		t.Fatal("unverified legacy range exported to stdout")
	}
	dest = filepath.Join(root, "must-not-exist.md")
	if err := run([]string{"report", child.Run.ID, dest}); err == nil {
		t.Fatal("unverified legacy range exported to file")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("failed report created output")
	}
}
