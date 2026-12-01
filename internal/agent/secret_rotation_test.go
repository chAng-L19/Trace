package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestReportDeliveryUsesPinnedSystemAfterRotation(t *testing.T) {
	const old, next = "test-retired-system-key", "test-current-system-key"
	p := &modelRetryProvider{}
	a, store := newTestAgent(t, p)
	a.prompt = "keep system hint " + old + " / " + next
	a.promptID = promptHash(a.prompt)
	id := createTestRun(t, a)
	store.ConfigureReportSecrets([]string{old})
	ctx := context.Background()
	first, err := a.preparePiRequest(ctx, id)
	if err != nil || first.SystemPrefix == nil {
		t.Fatalf("first request pin: %v", err)
	}
	_, err = store.Update(id, func(s *Snapshot) error {
		s.ReportDelivery = &ReportDeliveryState{Pending: true}
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "Retain this business conclusion."})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	resumed, err := New(reopened, p, "")
	if err != nil {
		t.Fatal(err)
	}
	reopened.ConfigureReportSecrets([]string{next})
	r, err := resumed.preparePiRequest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = resumed.complete(ctx, id, r); err != nil {
		t.Fatal(err)
	}
	s, err := reopened.loadRawLocked(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Requests) != 2 || len(p.requests) != 1 || s.Prompt != a.prompt || s.Run.PromptHash != a.promptID {
		t.Fatal("source prompt or request history changed")
	}
	for _, q := range []ModelRequest{s.Requests[1], p.requests[0]} {
		prefix, ok := q.pinnedPrefix(promptHash(s.Prompt))
		if !ok || prefix != "keep system hint [redacted] / [redacted]" || q.PromptHash != a.promptID || q.Purpose != "report_delivery" {
			t.Fatal("report prefix is not bound to both original prompt and masked bytes")
		}
		for _, m := range q.Messages {
			if strings.Contains(m.Content, old) || strings.Contains(m.Content, next) {
				t.Fatal("rotated secret in report delivery")
			}
		}
	}
	s.Requests[1].SystemPrefix.ViewHash = promptHash("corrupt")
	if _, _, _, err := projectReportDeliveryContext(&s); err == nil {
		t.Fatal("corrupt prefix accepted")
	}
}

func TestFencedReportChangedStepMasksRetiredSecret(t *testing.T) {
	const old = "retired-fenced-key"
	store, s := u7Store(t, "json")
	emit := func(step string) {
		raw, err := json.Marshal(map[string]Result{"trace_result": {Status: "failed", Summary: u7Text.ZhCN, Report: &u7Text, ReproductionSteps: []string{step + old}}})
		if err != nil {
			t.Fatal(err)
		}
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "Business result:\n```json\n" + string(raw) + "\n```"})
		s.Run.Status = StatusCompleted
		refreshResult(&s)
		if err = store.archiveReports(&s); err != nil {
			t.Fatal(err)
		}
	}
	store.ConfigureReportSecrets([]string{old})
	emit("previous step: ")
	if len(s.Reports) != 1 {
		t.Fatal("missing first receipt")
	}
	first := valueHash(s.Reports[0])
	source := s.Messages[len(s.Messages)-1].Content
	store.ConfigureReportSecrets([]string{"unrelated-new-key"})
	emit("changed step: ")
	if len(s.Reports) != 2 || valueHash(s.Reports[0]) != first || s.Messages[len(s.Messages)-2].Content != source || s.Reports[1].SourceDigest == s.Reports[0].SourceDigest {
		t.Fatal("source or prior receipt identity lost")
	}
	for i, r := range s.Reports {
		if len(r.Files) != 2 {
			t.Fatal("missing bilingual artifacts")
		}
		for _, f := range r.Files {
			body := u7Read(t, store, f.Hash)
			if strings.Contains(body, old) || !strings.Contains(body, []string{"previous step: [redacted]", "changed step: [redacted]"}[i]) || promptHash(body) != f.Hash {
				t.Fatal("incorrect fixed version projection")
			}
		}
	}
}

func TestFallbackChildReissueConsumesParentFieldMask(t *testing.T) {
	const old = "test-old-fallback-goal"
	a, store := newTestAgent(t, MockProvider{})
	pid := createTestRun(t, a)
	store.ConfigureReportSecrets([]string{old})
	child, err := store.Create("stable hint: "+old, "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	child.Run.ReportPolicy = "on_request"
	child.Run.ParentRunID = pid
	child.Run.ParentTaskID = "task"
	child.Messages = append(child.Messages, Message{Role: "user", Content: child.Run.Goal})
	resultValidationSource(t, &child, "fixed-proof", "read", "builtin", "original evidence")
	evidenceHash := child.Evidence[0].ContentHash
	parent, err := store.loadRawLocked(pid)
	if err != nil {
		t.Fatal(err)
	}
	w := AgentWorker{ID: "worker", TaskID: "task", RunID: child.Run.ID, Visit: 1}
	issue := func() (ChildReport, string) {
		if err := store.savePreparedLocked(child); err != nil {
			t.Fatal(err)
		}
		child, err = store.readReportSource(w.RunID)
		if err != nil {
			t.Fatal(err)
		}
		hash := childReportHash(&child)
		proof := valueHash(child.Evidence)
		r := a.storedChildReport(pid, w, &child, "completed", parent.ChildReports...)
		_, view, ok := strings.Cut(r.ReportPath, "&view_sha256=")
		if !ok || hash != r.SourceHash || hash != childReportHash(&child) || proof != valueHash(child.Evidence) || len(child.Reports) != 0 {
			t.Fatal("unbound fallback or modified business source")
		}
		if !appendChildReport(&parent, r) {
			t.Fatal("expected distinct receipt")
		}
		if err := store.savePreparedLocked(parent); err != nil {
			t.Fatal(err)
		}
		body, err := store.ChildReportVersion(w.RunID, r.SourceHash, view)
		if err != nil || promptHash(body) != view || strings.Contains(body, old) || !strings.Contains(body, "stable hint: [redacted]") {
			t.Fatalf("unsafe or unreadable issued view: %v", err)
		}
		return r, view
	}
	first, view := issue()
	pin := valueHash(first)
	store.ConfigureReportSecrets([]string{"replacement-fallback-key"})
	parent, err = store.loadRawLocked(pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ChildReportVersion(w.RunID, first.SourceHash, view); err != nil {
		t.Fatal(err)
	}
	before, err := store.Report(w.RunID)
	if err != nil || strings.Contains(before, old) || !strings.Contains(before, "stable hint: [redacted]") {
		t.Fatalf("readable child view ignored issued receipt: %v", err)
	}
	// Reopen an older receipt with a whole-render pin only. The current renderer
	// has different usage decoration, so validate against the fixed renderer first.
	parent.ChildReports[0].ReportFieldMasks = nil
	if err := store.savePreparedLocked(parent); err != nil {
		t.Fatal(err)
	}
	if body, err := store.Report(w.RunID); err != nil || body != before {
		t.Fatalf("exact legacy source/view not accepted: %v", err)
	}
	parent.ChildReports[0] = first
	if err := store.savePreparedLocked(parent); err != nil {
		t.Fatal(err)
	}
	child.Run.Goal = "Updated goal, with additional context: " + child.Run.Goal
	second, _ := issue()
	if first.SourceHash == second.SourceHash || valueHash(parent.ChildReports[0]) != pin || child.Evidence[0].ContentHash != evidenceHash {
		t.Fatal("old source identity rewritten")
	}
	if _, err := store.ChildReportVersion(w.RunID, first.SourceHash, view); err == nil {
		t.Fatal("obsolete source still downloadable")
	}
}

func TestNumericToolArgumentSecretExactMatch(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	store.ConfigureReportSecrets([]string{"829417"})
	const raw = `{ "pin": 829417, "near":18294170, "exp":829417e0, "ordinary":7 }`
	action := Action{Arguments: raw}
	q := ModelRequest{Messages: []Message{{Role: "assistant", ToolCalls: []ToolCall{{Arguments: action.Arguments}}}}}
	view := a.redactModelRequest(q)
	var got map[string]any
	if err := decodeToolJSON(json.RawMessage(wireMessages(view.Messages)[0].ToolCalls[0].Function.Arguments), &got); err != nil {
		t.Fatal(err)
	}
	if got["pin"] != "[redacted]" || got["near"] != json.Number("18294170") || got["exp"] != json.Number("829417e0") || got["ordinary"] != json.Number("7") || action.Arguments != raw || q.Messages[0].ToolCalls[0].Arguments != raw {
		t.Fatal("expected only exact numeric token masked in outgoing copy")
	}
}
