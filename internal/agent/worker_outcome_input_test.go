package agent

import (
	"context"
	"strings"
	"testing"
)

func TestOutcomeLegacyAuditDoesNotHideTools(t *testing.T) {
	a, parent, receiver := schedulingInbox(t, true, 0, 0)
	defer a.store.Close()
	defer a.CloseMCP()
	if _, err := a.store.Update(receiver, func(s *Snapshot) error {
		s.WorkerContext = &WorkerContext{RunID: receiver, ParentRunID: parent, TaskID: "task", WorkerID: "worker"}
		addEvent(s, "completion_deferred", "legacy outcome handoff", map[string]any{"reasons": []string{"delegated execution needs a trace_result handoff using existing observations: declare success, failed or incomplete and retain supported answers, evidence_ids and remaining work; do not repeat target execution to format the handoff"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	request, err := a.preparePiRequest(context.Background(), receiver)
	if err != nil {
		t.Fatal(err)
	}
	if request.Purpose == "outcome_delivery" || len(request.Tools) == 0 {
		t.Fatal("a historical completion audit hid ordinary tools or selected an outcome-only turn")
	}
}

func TestOutcomeWorkerDeliveryRetryAndCrossVisit(t *testing.T) {
	a, parent, receiver := schedulingInbox(t, true, 0, 0)
	defer a.store.Close()
	defer a.CloseMCP()
	if _, err := a.store.Update(receiver, func(s *Snapshot) error {
		s.WorkerContext = &WorkerContext{RunID: receiver, ParentRunID: parent, TaskID: "task", WorkerID: "worker"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	historyCount := func(id, content string) int {
		t.Helper()
		s, err := a.store.Load(receiver)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, message := range s.Messages {
			if message.ID == workerHistoryMessageID(parent, id) {
				if message.Role != "user" || !strings.Contains(message.Content, content) {
					t.Fatalf("delivery changed message identity or content: %+v", message)
				}
				count++
			}
		}
		return count
	}
	_, receipt, _, err := a.SendWorkerMessageOperation(parent, "parent", "worker", "new input", "report", "", "first-input")
	if err != nil {
		t.Fatal(err)
	}
	if count := historyCount(receipt.ID, "new input"); count != 0 {
		t.Fatal("enqueue acknowledgement appeared in receiver history")
	}
	if err := a.DeliverWorkerMessages(receiver); err != nil {
		t.Fatal(err)
	}
	if count := historyCount(receipt.ID, "new input"); count != 1 {
		t.Fatalf("receiver history has %d copies after initial delivery", count)
	}
	if _, err := a.store.Update(parent, func(s *Snapshot) error {
		for i := range s.WorkerMessages {
			if s.WorkerMessages[i].ID == receipt.ID {
				s.WorkerMessages[i].Delivered = false
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeliverWorkerMessages(receiver); err != nil {
		t.Fatal(err)
	}
	if count := historyCount(receipt.ID, "new input"); count != 1 {
		t.Fatalf("sender ACK retry duplicated receiver history: %d", count)
	}
	_, crossVisit, _, err := a.SendWorkerMessageOperation(parent, "parent", "worker", "input for continuing worker", "report", "", "cross-visit-input")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.Update(parent, func(s *Snapshot) error { s.Workers[0].Visit++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := a.DeliverWorkerMessages(receiver); err != nil {
		t.Fatal(err)
	}
	if count := historyCount(crossVisit.ID, "input for continuing worker"); count != 1 {
		t.Fatalf("ordinary message from the prior visit was dropped or duplicated: %d", count)
	}
}
