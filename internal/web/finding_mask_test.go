package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"trace/internal/agent"
)

func TestWebFindingReplacementMasksRetiredStep(t *testing.T) {
	testWebFindingHistory(t, "adjacent")
	t.Run("clean_then_reintroduce", func(t *testing.T) { testWebFindingHistory(t, "clean") })
}

func TestWebFindingThreeVersionsRequireAllMasks(t *testing.T) {
	t.Run("lost_v1", func(t *testing.T) { testWebFindingHistory(t, "lost_v1") })
	t.Run("both_old_fields_verifiable", func(t *testing.T) { testWebFindingHistory(t, "retained_v1") })
}

func observedWebFinding(t *testing.T, root string) (*Server, agent.Snapshot, agent.Finding) {
	t.Helper()
	const marker = "observed-marker"
	file := filepath.Join(t.TempDir(), "observation.txt")
	if err := os.WriteFile(file, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"path": file})
	calls := 0
	body := agent.ReportText{ZhCN: "执行已经返回观察标记；本记录只描述此项检查，影响与清理状态仍需独立核对。", En: "The execution returned the observed marker. This record describes only that check; impact and cleanup remain subject to independent verification."}
	s := findingMaskServer(t, root, providerFunc(func(_ context.Context, _ agent.ModelRequest) (agent.ModelResponse, error) {
		calls++
		if calls == 1 {
			return agent.ModelResponse{ToolCalls: []agent.ToolCall{{ID: "probe", Name: "read", Arguments: string(args)}}, StopReason: "tool_calls"}, nil
		}
		raw, _ := json.Marshal(map[string]agent.ReportText{"trace_report": body})
		return agent.ModelResponse{Content: "observed\n\n```json\n" + string(raw) + "\n```", StopReason: "stop"}, nil
	}))
	a := s.a
	run, err := s.store.Create("observe fixture", agent.DefaultPrompt, a.PromptHash())
	if err != nil {
		t.Fatal(err)
	}
	run, err = a.Run(context.Background(), run.Run.ID)
	if err != nil || len(run.Evidence) == 0 {
		t.Fatalf("missing real observation: %v", err)
	}
	proof := run.Evidence[0]
	f := agent.Finding{ID: "entry", Title: "observation", Severity: "info", RootCause: "fixture", Impact: "returned marker", Remediation: "fixture", EvidenceIDs: []string{proof.ID}, Predicate: agent.EvidencePredicate{Kind: "contains", Value: marker}, Report: &body}
	return s, run, f
}

func testWebFindingHistory(t *testing.T, scenario string) {
	const old = "retired-web-finding-key"
	s, run, f := observedWebFinding(t, t.TempDir())
	st, proof := s.store, run.Evidence[0]
	post := func(steps ...string) agent.ReportArchive {
		f.ReproductionSteps = steps
		response := request(t, s.Handler(), "POST", "/api/runs/"+run.Run.ID+"/findings", f, 200)
		var after agent.Snapshot
		if err := json.Unmarshal(response.Body.Bytes(), &after); err != nil {
			t.Fatal(err)
		}
		for _, m := range after.Messages {
			if strings.Contains(m.Content, old) {
				t.Fatal("fixture accidentally retained step in message history")
			}
		}
		if len(after.Findings) != 1 || after.Findings[0].ReproductionSteps[0] != steps[0] || after.Evidence[0].ContentHash != proof.ContentHash {
			t.Fatal("finding or evidence was overwritten by display data")
		}
		for i := len(after.Reports) - 1; i >= 0; i-- {
			if r := after.Reports[i]; r.Kind == "finding" && r.SubjectID == f.ID {
				return r
			}
		}
		t.Fatal("no finding receipt")
		return agent.ReportArchive{}
	}
	st.ConfigureReportSecrets([]string{old})
	firstStep := "first step: " + old
	first := post(firstStep)
	const next = "replacement-finding-key"
	st.ConfigureReportSecrets([]string{next})
	steps := []string{"changed step: " + old}
	want := []string{"first step: [redacted]", "changed step: [redacted]"}
	if scenario == "clean" {
		steps = []string{"clean revision only"}
		want[1] = steps[0]
	}
	if scenario == "lost_v1" || scenario == "retained_v1" {
		steps = []string{"changed step: " + next}
		if scenario == "retained_v1" {
			// The receipt pins the individual step and the composed original separately.
			original := strings.Join([]string{f.Title, f.RootCause, f.Impact, f.Remediation, firstStep}, "\n\n")
			steps = append(steps, firstStep, original)
		}
	}
	second := post(steps...)
	receipts := []agent.ReportArchive{first, second}
	if first.ID == second.ID || first.SourceDigest == second.SourceDigest {
		t.Fatal("finding source failed to advance")
	}
	if scenario != "adjacent" {
		st.ConfigureReportSecrets([]string{"third-finding-key"})
		if scenario == "retained_v1" {
			receipts = append(receipts, post("new sentence: "+old+" and "+next))
			want = append(want, "new sentence: [redacted] and [redacted]")
		} else {
			before, err := st.Load(run.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.ReproductionSteps = []string{"new sentence: " + old}
			request(t, s.Handler(), "POST", "/api/runs/"+run.Run.ID+"/findings", f, 409)
			after, err := st.Load(run.Run.ID)
			if err != nil || !reflect.DeepEqual(before.Reports, after.Reports) || !reflect.DeepEqual(before.Findings, after.Findings) || !reflect.DeepEqual(before.Evidence, after.Evidence) {
				t.Fatal("rejected third revision changed stored finding, evidence or receipts")
			}
		}
	}
	for i, r := range receipts {
		for _, lang := range []string{"en", "zh-CN"} {
			ref, text, err := st.ReportDocument(run.Run.ID, r.ID, lang)
			if err != nil || strings.Contains(text, old) || strings.Contains(text, next) || !strings.Contains(text, want[i]) {
				t.Fatalf("%s v%d displayed unchecked secret or lost step: %v", lang, i+1, err)
			}
			if fmt.Sprintf("%x", sha256.Sum256([]byte(text))) != ref.Hash {
				t.Fatal("served bytes differ from CAS hash")
			}
			matched := false
			for _, f := range r.Files {
				if f.Hash == ref.Hash {
					matched = true
				}
			}
			if !matched {
				t.Fatal("fixed receipt changed")
			}
		}
	}
}
