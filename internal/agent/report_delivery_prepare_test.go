package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestReportOnlyEnglishCompletesOriginalChineseClaim(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, root := u7Store(t, backend)
			before, err := store.Update(root.Run.ID, func(s *Snapshot) error {
				s.Run.ReportPolicy = "all"
				resultValidationSource(t, s, "proof", "read", "builtin", "saved proof")
				resultValidationClaim(t, s, Result{Status: "success", Summary: "Saved result", EvidenceIDs: []string{"proof"}, Report: &ReportText{ZhCN: u7Text.ZhCN}})
				continueForReport(s)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			missing := pendingReportDocuments(&before)
			if len(missing) != 1 || len(missing[0].MissingLanguages) != 1 || missing[0].MissingLanguages[0] != "en" || missing[0].Existing.ZhCN != u7Text.ZhCN {
				t.Fatalf("expected only English to be missing: %+v", missing)
			}
			raw, err := json.Marshal(map[string]ReportText{"trace_report": {SourceDigest: missing[0].SourceDigest, En: u7Text.En}})
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.Update(root.Run.ID, func(s *Snapshot) error {
				s.Messages = append(s.Messages, Message{Role: "assistant", ReportOnly: true, Content: string(raw)})
				s.Run.Status = StatusCompleted
				continueForReport(s)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			want := ReportText{SourceDigest: missing[0].SourceDigest, ZhCN: u7Text.ZhCN, En: u7Text.En}
			if after.Result.Report == nil || *after.Result.Report != want || reportDeliveryPending(&after) || after.Run.Status != StatusCompleted || !store.ReportFilesComplete(&after) {
				t.Fatalf("single-language reply lost the original or remained pending: %+v %+v", after.Result.Report, after.ReportDelivery)
			}
			if before.Result.Status != "success" || workerBusinessSourceHash(&before) != workerBusinessSourceHash(&after) {
				t.Fatal("translation changed the business ledger")
			}
		})
	}
}

func TestWorkerReportPrepareOverflowKeepsParentDependency(t *testing.T) {
	a, store, id, w := settlementFixture(t)
	const marker = "saved proof"
	if _, err := store.Update(id, func(s *Snapshot) error { s.Plan.Tasks[0].SuccessContains = marker; return nil }); err != nil {
		t.Fatal(err)
	}
	unlock, err := store.AcquireRunLock(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var business string
	child, err := a.runChildOperation(context.Background(), id, w, func(local *Agent, ctx context.Context, runID string) (Snapshot, error) {
		before, err := store.Update(runID, func(s *Snapshot) error {
			s.Run.ReportPolicy, s.Run.SuccessContains = "all", marker
			s.Run.Context = ContextConfig{WindowTokens: 500, OutputReserve: 100, CompactionMode: "semantic"}
			resultValidationSource(t, s, "proof", "read", "builtin", marker)
			resultValidationClaim(t, s, Result{Status: "success", Summary: "Saved result", EvidenceIDs: []string{"proof"}})
			return nil
		})
		if err != nil {
			return Snapshot{}, err
		}
		business = workerBusinessSourceHash(&before)
		if _, err := local.preparePiRequest(ctx, runID); !errors.Is(err, errPiHalt) {
			t.Fatalf("completed worker prepared an unnecessary report request: %v", err)
		}
		return store.Load(runID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if child.Run.Status != StatusCompleted || child.Run.PauseReason != "" || reportDeliveryPending(&child) || len(pendingReportDocuments(&child)) == 0 || store.ReportFilesComplete(&child) || len(child.Requests) != 1 {
		t.Fatalf("missing report forced preparation or lost diagnostics: %+v %+v requests=%d", child.Run, child.ReportDelivery, len(child.Requests))
	}
	parent, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	settled := parent.Workers[0]
	if child.Result.Status != "success" || workerBusinessSourceHash(&child) != business || settled.Visit != w.Visit || settled.Status != "completed" || settled.CleanupStatus != "completed" || settled.SettledVisit == nil || *settled.SettledVisit != w.Visit || !child.WorkerSettlement.matches(id, settled) || parent.Plan.Tasks[0].Status != "verified" || !hasString(parent.Plan.Frontier, "next") {
		t.Fatalf("missing report revoked verified work or its dependent: %+v %+v", settled, parent.Plan)
	}
	if _, err := a.ClaimTask(id, "next", "consumer", 30); err != nil {
		t.Fatalf("verified dependency wasn't claimable: %v", err)
	}
}

func TestRootChildOnlyPrepareLeavesQueuedInputUnread(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	for _, kind := range []string{"steer", "follow_up"} {
		if _, err := a.QueueMessage(id, kind, "saved for next business turn: "+kind); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.WithValue(context.Background(), reportResumeKey{}, "root-report-source")
	if _, err := a.preparePiRequest(ctx, id); !errors.Is(err, errPiHalt) {
		t.Fatalf("child-only report context prepared a model request: %v", err)
	}
	s, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Requests) != 0 || len(s.Mailbox) != 2 || !s.Mailbox[0].Pending() || !s.Mailbox[1].Pending() {
		t.Fatalf("child-only report prepare acknowledged business input: %+v", s.Mailbox)
	}
	for _, m := range s.Messages {
		if strings.Contains(m.Content, "saved for next business turn:") {
			t.Fatal("queued business message entered history")
		}
	}
}
