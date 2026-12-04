package agent

import (
	"fmt"
	"testing"
)

func TestWorkerSettlementPausedFailedCancellationRecoversAfterParentWriteFailure(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, status := range []Status{StatusPaused, StatusFailed} {
			for _, control := range []string{"worker", "child"} {
				t.Run(backend+"/"+string(status)+"/"+control, func(t *testing.T) {
					a, store, id, w := settlementFixture(t)
					if err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
						s.Run.Status = status
						if status == StatusPaused {
							s.Run.PauseReason = "waiting_input:decision"
						} else {
							s.Run.Error = "execution failed before cancellation"
						}
						s.Actions = append(s.Actions, Action{RequestID: "historical", CallID: "unknown", Name: "external", Adapter: "mcp", Arguments: "{}", Status: "uncertain"})
					}); err != nil {
						t.Fatal(err)
					}
					if backend == "sqlite" {
						if err := store.Close(); err != nil {
							t.Fatal(err)
						}
						if err := MigrateStoreToSQLite(store.root); err != nil {
							t.Fatal(err)
						}
						var err error
						store, err = NewStore(store.root)
						if err != nil {
							t.Fatal(err)
						}
						a.store = store
					}
					t.Cleanup(func() { store.Close() })
					before, err := store.Load(w.RunID)
					if err != nil || !before.WorkerSettlement.matches(id, w) || before.WorkerSettlement.CleanupStatus != "completed" {
						t.Fatalf("missing original cleanup receipt: %+v %v", before.WorkerSettlement, err)
					}
					var restore func()
					if backend == "json" {
						restore, _ = settlementRenameFailure(t, store, id)
					} else {
						db, err := store.sqliteDB()
						if err != nil {
							t.Fatal(err)
						}
						if _, err := db.Exec(fmt.Sprintf("CREATE TRIGGER reject_cancel_candidate_parent BEFORE INSERT ON events WHEN NEW.run_id = '%s' BEGIN SELECT RAISE(ABORT, 'cancel candidate parent commit failure'); END", id)); err != nil {
							t.Fatal(err)
						}
						restore = func() {
							if _, err := db.Exec("DROP TRIGGER reject_cancel_candidate_parent"); err != nil {
								t.Fatal(err)
							}
						}
					}
					if control == "worker" {
						_, err = a.CancelWorkerVisit(id, w.ID, &w.Visit)
					} else {
						_, err = a.Cancel(w.RunID)
					}
					restore()
					if err == nil {
						t.Fatal("parent cancellation commit did not fail")
					}
					parent, err := store.Load(id)
					if err != nil || parent.Workers[0].Status != string(status) || parent.Plan.Tasks[0].Status != string(status) {
						t.Fatalf("failed cancellation changed the prior parent state: %+v %+v %v", parent.Workers, parent.Plan, err)
					}
					child, err := store.Load(w.RunID)
					if err != nil || child.Run.Status != StatusCancelled {
						t.Fatalf("child cancellation was not committed: %+v %v", child.Run, err)
					}
					for pass := 0; pass < 2; pass++ {
						if err := store.Close(); err != nil {
							t.Fatal(err)
						}
						reopened, err := NewStore(store.root)
						if err != nil {
							t.Fatal(err)
						}
						store = reopened
						a, err = New(store, MockProvider{}, "")
						if err != nil {
							t.Fatal(err)
						}
						if pass == 0 {
							err = a.reconcileWorkerSettlements(id)
							if err == nil {
								parent, err = store.Load(id)
							}
						} else {
							parent, err = a.RecoverWorkers(id)
						}
						if err != nil || parent.Workers[0].Status != "cancelled" || parent.Plan.Tasks[0].Status != "cancelled" || parent.Workers[0].CleanupStatus != "completed" || parent.Workers[0].Visit != w.Visit || occupiedWorkerSlots(&parent) != 0 || hasString(parent.Plan.Frontier, "next") {
							t.Fatalf("pass %d did not recover the cancelled original visit: %+v %+v %v", pass, parent.Workers, parent.Plan, err)
						}
						if finished, messages := settlementCounts(parent); finished != 1 || messages != 2 {
							t.Fatalf("recovery duplicated settlement: finished=%d messages=%d", finished, messages)
						}
					}
					child, err = store.Load(w.RunID)
					if err != nil || valueHash(child.WorkerSettlement) != valueHash(before.WorkerSettlement) || valueHash(child.Actions) != valueHash(before.Actions) || len(child.Requests) != len(before.Requests) || len(child.Evidence) != len(before.Evidence) || len(child.Actions) != 1 || child.Actions[0].Status != "uncertain" {
						t.Fatalf("recovery rewrote cleanup proof or replayed unknown execution: %+v %v", child.Actions, err)
					}
				})
			}
		}
	}
}
