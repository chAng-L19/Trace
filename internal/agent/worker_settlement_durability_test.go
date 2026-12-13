package agent

import (
	"context"
	"errors"
	"testing"
)

func TestWorkerSettlementPublishedSyncFailureRemainsPendingUntilConfirmed(t *testing.T) {
	for _, status := range []Status{StatusCompleted, StatusWaitingTool} {
		t.Run(string(status), func(t *testing.T) {
			a, store, id, w := settlementFixture(t)
			original := errors.New("parent settlement directory sync failure")
			parentPublication, failing := false, true
			writes, syncs := 0, 0
			store.beforePersist = func(got string) {
				parentPublication = got == id
				writes++
			}
			store.syncDirectory = func(path string) error {
				if parentPublication {
					syncs++
					if failing {
						return original
					}
				}
				return syncStoreDirectory(path)
			}
			t.Cleanup(func() {
				store.beforePersist = nil
				store.syncDirectory = nil
			})
			err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
				s.Run.Status = status
				if status == StatusWaitingTool {
					s.Actions = append(s.Actions, Action{RequestID: "original", CallID: "unknown", Name: "external", Adapter: "mcp", Arguments: "{}", Status: "uncertain"})
				}
			})
			if !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) || syncs != 1 {
				t.Fatalf("missing published parent sync failure: %v syncs=%d", err, syncs)
			}
			parent, err := store.Load(id)
			if err != nil || parent.Workers[0].SettledVisit == nil || *parent.Workers[0].SettledVisit != w.Visit {
				t.Fatalf("rename did not publish the original visit: %+v %v", parent.Workers, err)
			}
			child, err := store.Load(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			writes = 0
			for range 3 {
				_, recoverErr := a.RecoverWorkers(id)
				checkpointErr := a.reconcileWorkerSettlements(id)
				stopErr := a.StopWorkers(context.Background())
				for _, err := range []error{recoverErr, checkpointErr, stopErr} {
					if !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) {
						t.Fatalf("unchanged visit swallowed pending durability failure: %v", err)
					}
				}
			}
			if writes != 0 || syncs != 7 {
				t.Fatalf("confirmation republished or skipped the Store sync boundary: writes=%d syncs=%d", writes, syncs)
			}
			failing = false
			if err := a.reconcileWorkerSettlements(id); err != nil {
				t.Fatal(err)
			}
			if err := a.StopWorkers(context.Background()); err != nil || syncs != 8 {
				t.Fatalf("successful directory sync did not settle the pending error: %v syncs=%d", err, syncs)
			}
			for range 4 {
				if _, err := a.RecoverWorkers(id); err != nil {
					t.Fatal(err)
				}
				if err := a.reconcileWorkerSettlements(id); err != nil {
					t.Fatal(err)
				}
			}
			if writes != 0 || syncs != 8 {
				t.Fatalf("confirmed visit kept republishing or syncing: writes=%d syncs=%d", writes, syncs)
			}
			after, err := store.Load(id)
			if err != nil || valueHash(parent) != valueHash(after) {
				t.Fatalf("durability confirmation changed parent business state: %v", err)
			}
			after, err = store.Load(w.RunID)
			if err != nil || valueHash(child) != valueHash(after) {
				t.Fatalf("durability confirmation replayed or changed child evidence: %v", err)
			}
		})
	}
}
