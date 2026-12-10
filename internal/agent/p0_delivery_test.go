package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestP0ChildReportsMultipleAndBounded(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	if _, err := a.SetPlan(id, []PlanTask{{ID: "one", Goal: "first"}, {ID: "two", Goal: "second"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(id, func(s *Snapshot) error { s.Run.Status = StatusRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"one", "two"} {
		if _, err := a.DispatchTask(context.Background(), id, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := waitAllTestWorkers(a, context.Background(), id, 5); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ChildReports(id)
	if err != nil || len(rows) != 2 || rows[0].SourceRunID == rows[1].SourceRunID {
		t.Fatalf("multi-child %+v %v", rows, err)
	}
	p, err := store.Load(id)
	if err != nil || p.Run.Status != StatusRunning {
		t.Fatalf("parent stopped %v", err)
	}
	bounded, err := store.ChildReportsFrom(p, 1)
	if err != nil || len(bounded) != 1 {
		t.Fatal("bounded projection")
	}
	for _, r := range rows {
		if r.SourceStatus != "available" {
			t.Fatalf("source %+v", r)
		}
		if _, err := store.ReportVersion(r.SourceRunID, r.SourceHash); err != nil {
			t.Fatal(err)
		}
	}
}

func TestP0ExplicitParentInterfaceContext(t *testing.T) {
	a, store, id := contextFixture(t, "known-interface")
	parent, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{ID: "interface", Goal: "use known interface", CompletionCriteria: "describe result", ContextEvidenceIDs: []string{parent.Evidence[0].ID}}
	c, err := a.newWorkerContext(&parent, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Evidence) != 1 || c.Evidence[0].SourceRunID != id || c.Evidence[0].ContentHash != parent.Evidence[0].ContentHash || c.CompletionCriteria != task.CompletionCriteria {
		t.Fatalf("source %+v", c)
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "unrelated-parent-history") {
		t.Fatal("full history copied")
	}
	if _, err := a.UpdatePlan(id, []PlanTask{task}, "append"); err != nil {
		t.Fatal(err)
	}
	task.ID = "bad"
	task.ContextEvidenceIDs = []string{"not-real"}
	if _, err := a.UpdatePlan(id, []PlanTask{task}, "append"); err == nil {
		t.Fatal("missing source accepted")
	}
}

func TestP0ChildReportSettlementAndSourceChanges(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
		s.Run.Status = StatusCompleted
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "child conclusion without predicate"})
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ChildReports(id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("reports %v %+v", err, rows)
	}
	if rows[0].SourceStatus != "available" || rows[0].SourceHash == "" || !strings.Contains(rows[0].Summary, "child conclusion") {
		t.Fatalf("report %+v", rows[0])
	}
	original := rows[0].SourceHash
	if _, err = store.Update(id, func(s *Snapshot) error { return a.applyWorkerSettlementLocked(s, w) }); err != nil {
		t.Fatal(err)
	}
	p, _ := store.Load(id)
	if len(p.ChildReports) != 1 || len(p.WorkerMessages) != 1 || len(p.Evidence) != 0 || p.Result.Status == "success" {
		t.Fatal("receipt duplicated or child promoted to parent")
	}
	report, err := store.Report(id)
	if err != nil || !strings.Contains(report, "child conclusion") {
		t.Fatalf("parent report %v", err)
	}
	if _, err = store.Update(w.RunID, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "assistant", Content: "changed conclusion"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = store.ChildReports(id)
	if err != nil || rows[0].SourceStatus != "changed" || rows[0].SourceHash != original {
		t.Fatalf("source mutation %v %+v", err, rows)
	}
	if _, err = store.ReportVersion(w.RunID, original); err == nil {
		t.Fatal("changed version exported as original")
	}
	if _, err = store.Update(w.RunID, func(s *Snapshot) error { s.Run.Deleted = true; return nil }); err != nil {
		t.Fatal(err)
	}
	rows, err = store.ChildReports(id)
	if err != nil || rows[0].SourceStatus != "unavailable" {
		t.Fatalf("deleted source %v %+v", err, rows)
	}
}

func TestP0ChildReportVisitIdentity(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	if err := settlementOperation(t, a, store, id, w, func(s *Snapshot) { s.Run.Status = StatusPaused; s.Run.PauseReason = "checkpoint" }); err != nil {
		t.Fatal(err)
	}
	old, _ := store.ChildReports(id)
	if _, err := store.Update(id, func(s *Snapshot) error { s.Workers[0].Visit++; s.Workers[0].SettledVisit = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ChildReports(id)
	if err != nil || rows[0].Current || rows[0].SourceStatus != "historical" || rows[0].SourceHash != old[0].SourceHash {
		t.Fatalf("old visit %+v %v", rows, err)
	}
	if _, err = store.Update(id, func(s *Snapshot) error { return a.applyWorkerSettlementLocked(s, s.Workers[0]) }); err == nil {
		t.Fatal("old receipt accepted for new visit")
	}
}

func TestP0ActivityReceiptsNeverAssertSourceValidity(t *testing.T) {
	parent := Snapshot{Run: Run{ID: "parent"}, Workers: []AgentWorker{{ID: "w", RunID: "child", TaskID: "task", Visit: 2}}, ChildReports: []ChildReport{{ParentRunID: "parent", SourceRunID: "child", WorkerID: "w", TaskID: "task", Visit: 1, SourceStatus: "available"}, {ParentRunID: "parent", SourceRunID: "child", WorkerID: "w", TaskID: "task", Visit: 2, SourceStatus: "available", Findings: []string{"fixed"}}}}
	rows := ChildReportReceipts(parent, 1)
	if len(rows) != 1 || !rows[0].Current || rows[0].SourceStatus != "not_checked" {
		t.Fatalf("activity %+v", rows)
	}
	rows[0].Findings[0] = "mutated"
	if parent.ChildReports[1].Findings[0] != "fixed" || parent.ChildReports[1].SourceStatus != "available" {
		t.Fatal("projection mutated receipt")
	}
}

func TestP0ChildReportSameEvidenceIDDifferentRuns(t *testing.T) {
	a := stageScopeSnapshot(t, nil)
	b := stageScopeSnapshot(t, nil)
	a.Run.ID = "child-one"
	b.Run.ID = "child-two"
	b.Evidence[0].ID = a.Evidence[0].ID
	if childReportHash(&a) == childReportHash(&b) {
		t.Fatal("cross-run bare ID collision")
	}
	parent := Snapshot{}
	appendChildReport(&parent, ChildReport{SourceRunID: a.Run.ID, WorkerID: "a", TaskID: "a", Visit: 1, SourceHash: childReportHash(&a)})
	appendChildReport(&parent, ChildReport{SourceRunID: b.Run.ID, WorkerID: "b", TaskID: "b", Visit: 1, SourceHash: childReportHash(&b)})
	if len(parent.ChildReports) != 2 || len(parent.Evidence) != 0 {
		t.Fatal("reports collapsed or promoted evidence")
	}
}

func TestP0PlanPatchPreservesStartedContract(t *testing.T) {
	a, _ := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	task := PlanTask{ID: "started", Goal: "original", CompletionCriteria: "explain with sources"}
	if _, err := a.SetPlan(id, []PlanTask{task}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ClaimTask(id, task.ID, "manual", 30); err != nil {
		t.Fatal(err)
	}
	s, err := a.UpdatePlan(id, []PlanTask{{ID: "new", Goal: "next"}}, "append")
	if err != nil || len(s.Plan.Tasks) != 2 || !s.Plan.Tasks[0].Started {
		t.Fatalf("append %v", err)
	}
	s, err = a.UpdatePlan(id, []PlanTask{{ID: "new", Goal: "better next"}}, "patch")
	if err != nil || s.Plan.Tasks[0].CompletionCriteria != task.CompletionCriteria {
		t.Fatalf("patch %v", err)
	}
	task.CompletionCriteria = "weaker"
	if _, err = a.UpdatePlan(id, []PlanTask{task}, "patch"); err == nil {
		t.Fatal("started contract weakened")
	}
	if _, err = a.SetPlan(id, []PlanTask{{ID: "new", Goal: "next"}}); err == nil {
		t.Fatal("replace removed started task")
	}
}

func TestP0NaturalRootAndPendingStages(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	s, err := a.CreateConfigured("research", RunConfiguration{CompletionCriteria: "explain causes and unresolved questions"})
	if err != nil {
		t.Fatal(err)
	}
	if s.RootContract == nil || s.RootContract.CompletionCriteria == "" || len(s.Requirements) != 0 || s.Run.SuccessContains != "" {
		t.Fatal("natural criteria became fake machine predicate")
	}
	tasks := []PlanTask{{ID: "failed-path", Goal: "first method", Stage: true}}
	for i := 0; i < 51; i++ {
		tasks = append(tasks, PlanTask{ID: fmt.Sprint("pending-", i), Goal: "required remaining work", Stage: true})
	}
	if _, err = a.SetPlan(s.Run.ID, tasks); err != nil {
		t.Fatal(err)
	}
	s, err = store.Update(s.Run.ID, func(s *Snapshot) error {
		s.Plan.Tasks[0].Status = "abandoned"
		s.Run.Status = StatusCompleted
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	messages, events := len(s.Messages), len(s.Events)
	if planDispositionFailure(&s) != "" || continueForEvidence(&s) || s.Run.Status != StatusCompleted || s.Result.Status != "incomplete" || len(s.Messages) != messages || len(s.Events) != events {
		t.Fatal("pending stages were accepted, retried or recorded as terminal failure")
	}
	if _, err = store.Update(s.Run.ID, func(s *Snapshot) error { s.Requests = []ModelRequest{{ID: "started"}}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = a.SetRootContract(s.Run.ID, RootContract{Version: 2, Goal: "changed"}); err == nil {
		t.Fatal("late root mutation accepted")
	}
}

func TestP0NaturalCheckedCompletionVersusYield(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	s := stageScopeSnapshot(t, nil)
	s.Run.ID = id
	s.Run.ParentRunID = "parent"
	s.Run.ParentTaskID = "task"
	s.Run.Status = StatusRunning
	s.Run.SuccessContains = "true"
	if _, err := store.Update(id, func(dst *Snapshot) error { *dst = s; return nil }); err != nil {
		t.Fatal(err)
	}
	if yielded, err := a.YieldWorker(id, "review", "continue optional review"); err != nil || yielded.WorkerCheckpoint == nil || yielded.Run.Status != StatusPaused {
		t.Fatalf("passing predicate blocked an explicit yield: %+v %v", yielded.Run, err)
	}
	s.Run.Status = StatusCompleted
	s.Messages = append(s.Messages, Message{Role: "assistant", Content: "Observed successful result; finished."})
	refreshResult(&s)
	if s.Result.Status != "success" {
		t.Fatalf("natural verified completion %+v", s.Result)
	}
	s.Run.SuccessContains = "missing"
	s.Run.Status = StatusRunning
	if _, err := store.Update(id, func(dst *Snapshot) error { *dst = s; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.YieldWorker(id, "blocked", "inspect unresolved observation"); err != nil {
		t.Fatal(err)
	}
	s, _ = store.Load(id)
	if s.Run.Status != StatusPaused || s.Result.Status == "success" {
		t.Fatal("unfinished yield incorrectly completed")
	}
}

func TestP0PassedChecksFinishWithoutJSON(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	s := stageScopeSnapshot(t, nil)
	s.Run.ID = id
	s.Run.Status = StatusRunning
	s.Run.ParentRunID = "parent"
	s.Run.ParentTaskID = "task"
	s.Requirements = []VerificationRequirement{{ID: "observed", Description: "observed accepted output", Category: "goal", Predicate: EvidencePredicate{Kind: "json_equals", Pointer: "/ok", Expected: true}}}
	if _, err := store.Update(id, func(dst *Snapshot) error { *dst = s; return nil }); err != nil {
		t.Fatal(err)
	}
	checked, err := a.CheckEvidence(context.Background(), id, "observed", []string{s.Evidence[0].ID})
	if err != nil || len(unmetRequirements(&checked)) != 0 {
		t.Fatalf("check %v %+v", err, checked.Checks)
	}
	if yielded, err := a.YieldWorker(id, "review", "review remaining context"); err != nil || yielded.WorkerCheckpoint == nil || yielded.Run.Status != StatusPaused {
		t.Fatalf("passing checks blocked an explicit yield: %+v %v", yielded.Run, err)
	}
	checked.Run.Status = StatusCompleted
	checked.Messages = append(checked.Messages, Message{Role: "assistant", Content: "The requested observation passed its check."})
	refreshResult(&checked)
	if checked.Result.Status != "success" || len(checked.Result.EvidenceIDs) != 1 {
		t.Fatalf("plain checked final %+v", checked.Result)
	}
	checked.Run.Status = StatusPaused
	refreshResult(&checked)
	if checked.Result.Status == "success" {
		t.Fatal("pause promoted to success")
	}
}

func TestChildReportProjectionPreservesRowsAndEvidenceIDs(t *testing.T) {
	report := ChildReport{
		Findings:              make([]string, 5),
		Unresolved:            make([]string, 6),
		EvidenceIDs:           make([]string, 40),
		SupportingEvidenceIDs: make([]string, 36),
		ArtifactEvidenceIDs:   make([]string, 34),
		Remaining:             make([]RemainingWork, 5),
		Answers:               make([]Answer, 5),
		ReportFiles:           make([]ArtifactRef, 9),
	}
	report.ReportFiles[0].Preview = &ArtifactPreview{Path: "preview.txt"}
	for i := range report.EvidenceIDs {
		report.EvidenceIDs[i] = fmt.Sprintf("ev-%d", i)
	}
	for i := range report.SupportingEvidenceIDs {
		report.SupportingEvidenceIDs[i] = fmt.Sprintf("support-%d", i)
	}
	for i := range report.ArtifactEvidenceIDs {
		report.ArtifactEvidenceIDs[i] = fmt.Sprintf("artifact-%d", i)
	}
	report.Remaining[4].EvidenceIDs = []string{"ev-last", "ev-more"}
	report.Answers[4].EvidenceIDs = []string{"ev-answer-last"}
	_, body, ok := strings.Cut(childReportMessage(report), ": ")
	if !ok {
		t.Fatal("missing report body")
	}
	var projected ChildReport
	if err := json.Unmarshal([]byte(body), &projected); err != nil {
		t.Fatal(err)
	}
	if len(projected.Remaining) != 5 || len(projected.Answers) != 5 || len(projected.ReportFiles) != 9 {
		t.Fatalf("receipt rows were dropped: remaining=%d answers=%d report_files=%d", len(projected.Remaining), len(projected.Answers), len(projected.ReportFiles))
	}
	if len(projected.EvidenceIDs) != 40 || len(projected.SupportingEvidenceIDs) != 36 || len(projected.ArtifactEvidenceIDs) != 34 || !strings.Contains(body, "ev-answer-last") || !strings.Contains(body, "ev-last") {
		t.Fatalf("evidence references were dropped: %s", body)
	}
	if report.ReportFiles[0].Preview == nil || report.ReportFiles[0].Preview.Path != "preview.txt" {
		t.Fatal("model projection mutated the stored report preview")
	}
}

func TestChildReportMessagePreservesPersistedReceipt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, parent := u7Store(t, backend)
			worker := AgentWorker{ID: "worker", RunID: "child", TaskID: "task", Visit: 1}
			if _, err := store.Create("child", "prompt", "hash"); err != nil {
				t.Fatal(err)
			}
			answer := Answer{Title: strings.Repeat("title", 50), Summary: strings.Repeat("summary", 50), Value: strings.Repeat("value", 150)}
			remaining := RemainingWork{ID: "remaining", Goal: strings.Repeat("goal", 80), NextAction: strings.Repeat("action", 80)}
			report := ChildReport{ParentRunID: parent.Run.ID, SourceRunID: worker.RunID, WorkerID: worker.ID, TaskID: worker.TaskID, Visit: worker.Visit, Answers: []Answer{answer}, Remaining: []RemainingWork{remaining}}
			if _, err := store.Update(parent.Run.ID, func(snapshot *Snapshot) error {
				snapshot.Workers = []AgentWorker{worker}
				appendChildReport(snapshot, report)
				return appendWorkerMessage(snapshot, worker.ID, "parent", childReportMessage(report))
			}); err != nil {
				t.Fatal(err)
			}
			persisted, err := store.Load(parent.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := persisted.ChildReports[0]
			if got.Answers[0].Title != answer.Title || got.Answers[0].Summary != answer.Summary || got.Answers[0].Value != answer.Value || got.Remaining[0].Goal != remaining.Goal || got.Remaining[0].NextAction != remaining.NextAction {
				t.Fatal("message projection mutated the persisted child receipt")
			}
			_, body, ok := strings.Cut(persisted.WorkerMessages[0].Content, ": ")
			var projected ChildReport
			if !ok || json.Unmarshal([]byte(body), &projected) != nil || projected.Answers[0].Title != excerpt(answer.Title, 180) || projected.Answers[0].Summary != excerpt(answer.Summary, 320) || projected.Answers[0].Value != excerpt(answer.Value, 600) || projected.Remaining[0].Goal != excerpt(remaining.Goal, 240) || projected.Remaining[0].NextAction != excerpt(remaining.NextAction, 240) {
				t.Fatal("worker message did not keep its bounded projection")
			}
		})
	}
}
