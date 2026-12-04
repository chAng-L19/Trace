package agent

import (
	"os"
	"testing"
)

func workerMessageCommitFailure(t *testing.T, store *Store, id string) func() {
	t.Helper()
	var restore func()
	if store.sqlite {
		db, err := store.sqliteDB()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("CREATE TRIGGER reject_worker_message_commit BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT, 'worker message commit fixture failure'); END"); err != nil {
			t.Fatal(err)
		}
	} else {
		store.beforePersist = func(got string) {
			if got == id && restore == nil {
				restore = dispatchBlockRename(t, store, id)
			}
		}
	}
	cleanup := func() {
		store.beforePersist = nil
		if restore != nil {
			restore()
			restore = nil
		}
		if store.sqlite {
			db, err := store.sqliteDB()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec("DROP TRIGGER IF EXISTS reject_worker_message_commit"); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(cleanup)
	return cleanup
}

func TestWorkerMessageRetryReturnsCommittedReceiptWithoutWrite(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, stage := range []string{"queued", "delivered"} {
			t.Run(backend+"/"+stage, func(t *testing.T) {
				store, initial := u7Store(t, backend)
				a, err := New(store, MockProvider{}, "")
				if err != nil {
					t.Fatal(err)
				}
				id := initial.Run.ID
				_, first, created, err := a.SendWorkerMessageOperation(id, "parent", "parent", "retained input", "help", "", "lost-ack")
				if err != nil || !created || first.ID == "" {
					t.Fatalf("initial send: %+v created=%v err=%v", first, created, err)
				}
				if stage == "delivered" {
					if err := a.DeliverWorkerMessages(id); err != nil {
						t.Fatal(err)
					}
				}
				before, err := store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				reopened, err := NewStore(store.root)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { reopened.Close() })
				restarted, err := New(reopened, MockProvider{}, "")
				if err != nil {
					t.Fatal(err)
				}
				unblock := workerMessageCommitFailure(t, reopened, id)
				snap, receipt, created, err := restarted.SendWorkerMessageOperation(id, "parent", "parent", "retained input", "help", "", "lost-ack")
				unblock()
				if err != nil || created || valueHash(receipt) != valueHash(before.WorkerMessages[0]) || valueHash(snap) != valueHash(before) {
					t.Fatalf("committed retry changed or required another write: receipt=%+v created=%v err=%v", receipt, created, err)
				}
				after, err := reopened.Load(id)
				if err != nil || valueHash(after) != valueHash(before) {
					t.Fatalf("retry changed durable inbox/history: %v", err)
				}
			})
		}
	}
}

func TestWorkerMessageFailedCommitHasNoCreatedReceipt(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, before := u7Store(t, backend)
			a, err := New(store, MockProvider{}, "")
			if err != nil {
				t.Fatal(err)
			}
			id := before.Run.ID
			before, err = store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			unblock := workerMessageCommitFailure(t, store, id)
			snap, receipt, created, sendErr := a.SendWorkerMessageOperation(id, "parent", "parent", "new input", "report", "", "first-send")
			unblock()
			if sendErr == nil || created || receipt.ID != "" || snap.Run.ID != "" {
				t.Fatalf("uncommitted input exposed a success receipt: snapshot=%s receipt=%+v created=%v err=%v", snap.Run.ID, receipt, created, sendErr)
			}
			after, err := store.Load(id)
			if err != nil || valueHash(after) != valueHash(before) {
				t.Fatalf("failed send changed durable state: %v", err)
			}
			if _, err := store.WorkerMessageOperation(id, "first-send"); !os.IsNotExist(err) {
				t.Fatalf("uncommitted operation found: %v", err)
			}
			_, receipt, created, err = a.SendWorkerMessageOperation(id, "parent", "parent", "new input", "report", "", "first-send")
			if err != nil || !created || receipt.ID == "" {
				t.Fatalf("retry after failed commit did not create input: %+v created=%v err=%v", receipt, created, err)
			}
		})
	}
}

func TestWorkerMessageRetryPreservesSourceRevocation(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"commit", "failure"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				store, initial := u7Store(t, backend)
				a, err := New(store, MockProvider{}, "")
				if err != nil {
					t.Fatal(err)
				}
				id := initial.Run.ID
				if _, _, _, err := a.SendWorkerMessageOperation(id, "parent", "parent", "retained input", "report", "", "existing"); err != nil {
					t.Fatal(err)
				}
				stale := workerReportNoopRaw(t, store, id)
				stale.Assets = []Asset{{ID: "stale", Coverage: "verified", Predicate: "proof", EvidenceIDs: []string{"missing-proof"}}}
				unlock, err := store.acquireStoreLock()
				if err != nil {
					t.Fatal(err)
				}
				err = store.saveLocked(stale)
				unlock()
				if err != nil {
					t.Fatal(err)
				}
				writes := 0
				var unblock func()
				if mode == "failure" {
					unblock = workerMessageCommitFailure(t, store, id)
				} else {
					store.beforePersist = func(got string) {
						if got == id {
							writes++
						}
					}
					t.Cleanup(func() { store.beforePersist = nil })
				}
				snap, receipt, created, sendErr := a.SendWorkerMessageOperation(id, "parent", "parent", "retained input", "report", "", "existing")
				store.beforePersist = nil
				if unblock != nil {
					unblock()
				}
				after := workerReportNoopRaw(t, store, id)
				if mode == "failure" {
					if sendErr == nil || created || receipt.ID != "" || snap.Run.ID != "" || valueHash(after) != valueHash(stale) {
						t.Fatalf("source revocation failure was hidden or committed: %+v created=%v err=%v", receipt, created, sendErr)
					}
				} else if sendErr != nil || created || writes != 1 || after.Assets[0].Coverage != "uncertain" || len(after.WorkerMessages) != 1 || after.Run.EventSeq <= stale.Run.EventSeq || valueHash(snap) != valueHash(after) {
					t.Fatalf("retry lost revocation or rewrote the parent: writes=%d created=%v err=%v", writes, created, sendErr)
				}
			})
		}
	}
}
