package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"trace/internal/worker"
)

func TestExecRecoveryOwnedCleanupSkipsUnchangedFailureAndRecovers(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, backend, 1)
			w := workers[0]
			root := t.TempDir()
			err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Actions = []Action{{RequestID: "original", CallID: "unknown", Name: "exec", Adapter: "exec", Arguments: "{}", Status: "started", ResourceOwner: worker.ResourceOwner(w.RunID, "original", "unknown"), ResourceRoot: root, ResourceRootIdentity: "original-root"}}
			})
			var cleanup *workerToolCleanupError
			if !errors.As(err, &cleanup) {
				t.Fatalf("missing actual unsettled tool cleanup: %v", err)
			}
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if unlock != nil {
					unlock()
				}
			}()
			writes := map[string]int{}
			store.beforePersist = func(got string) { writes[got]++ }
			t.Cleanup(func() { store.beforePersist = nil })
			identityCalls, cleanupCalls := 0, 0
			cleanupErr := errors.New("owned resource still populated")
			identity := func(got string) (string, error) {
				identityCalls++
				if got != root {
					t.Fatalf("substituted persisted resource root: %q", got)
				}
				return "original-root", nil
			}
			clean := func(got, run, request, call string) error {
				cleanupCalls++
				if got != root || run != w.RunID || request != "original" || call != "unknown" {
					t.Fatalf("cleanup changed execution owner: %q %q %q %q", got, run, request, call)
				}
				return cleanupErr
			}
			first, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
			if err != nil || writes[w.RunID] != 1 || len(writes) != 1 || first.Actions[0].Status != "uncertain" || first.Actions[0].ResourceCleanupStatus != "uncertain" || first.Actions[0].ResourceCleanupError != cleanupErr.Error() || first.WorkerSettlement.CleanupStatus != "uncertain" {
				t.Fatalf("first owner cleanup failure was not recorded once: %+v writes=%v err=%v", first.Actions, writes, err)
			}
			unchanged := func(before Snapshot) {
				t.Helper()
				beforeCalls := cleanupCalls
				for range 4 {
					after, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
					if err != nil || valueHash(before) != valueHash(after) {
						t.Fatalf("unchanged cleanup rewrote the original visit: %v", err)
					}
				}
				if writes[w.RunID] != 1 || len(writes) != 1 || cleanupCalls != beforeCalls+4 || identityCalls != cleanupCalls {
					t.Fatalf("unchanged owner skipped verification or republished: identity=%d cleanup=%d writes=%v", identityCalls, cleanupCalls, writes)
				}
			}
			unchanged(first)
			cleanupErr = errors.New("owned resource cleanup permission changed")
			writes = map[string]int{}
			changed, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
			if err != nil || writes[w.RunID] != 1 || changed.Actions[0].ResourceCleanupError != cleanupErr.Error() {
				t.Fatalf("later cleanup change was lost: %+v writes=%v err=%v", changed.Actions, writes, err)
			}
			unchanged(changed)
			cleanupErr = nil
			writes = map[string]int{}
			settled, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
			if err != nil || writes[w.RunID] != 1 || len(writes) != 1 || settled.Actions[0].ResourceCleanupStatus != "completed" || settled.WorkerSettlement.CleanupStatus != "completed" || !settled.WorkerSettlement.matches(id, w) || identityCalls != 11 || cleanupCalls != 11 {
				t.Fatalf("successful cleanup did not converge once on the original visit: %+v receipt=%+v writes=%v calls=%d/%d err=%v", settled.Actions, settled.WorkerSettlement, writes, identityCalls, cleanupCalls, err)
			}
			unlock()
			unlock = nil
			if err := a.reconcileWorkerSettlements(id); err != nil {
				t.Fatal(err)
			}
			parent, err := store.Load(id)
			if err != nil || parent.Workers[0].Status != "uncertain" || parent.Workers[0].CleanupStatus != "completed" || parent.Workers[0].Visit != w.Visit || occupiedWorkerSlots(&parent) != 1 || writes[id] != 1 || writes[w.RunID] != 1 {
				t.Fatalf("cleanup completion lost unknown business ownership: %+v writes=%v err=%v", parent.Workers, writes, err)
			}
			writes = map[string]int{}
			for range 4 {
				if err := a.reconcileWorkerSettlements(id); err != nil {
					t.Fatal(err)
				}
			}
			child, err := store.Load(w.RunID)
			if err != nil || len(writes) != 0 || valueHash(child) != valueHash(settled) || child.Actions[0].Status != "uncertain" || child.Actions[0].Result != nil || !child.Actions[0].FinishedAt.IsZero() || len(child.Requests) != 0 || len(child.Evidence) != 0 {
				t.Fatalf("settled cleanup rewrote or replayed unknown execution: %+v writes=%v err=%v", child.Actions, writes, err)
			}
			if err := a.StopWorkers(context.Background()); err != nil {
				t.Fatalf("current successful cleanup retained a stale tool error: %v", err)
			}
		})
	}
}

func TestExecRecoveryOwnedCleanupPublishedSyncFailureRemainsPending(t *testing.T) {
	for _, cleanupCompleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleanup_failed", true: "cleanup_completed"}[cleanupCompleted], func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, "json", 1)
			w := workers[0]
			root := t.TempDir()
			err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Actions = []Action{{RequestID: "original", CallID: "unknown", Name: "exec", Adapter: "exec", Status: "started", ResourceOwner: worker.ResourceOwner(w.RunID, "original", "unknown"), ResourceRoot: root, ResourceRootIdentity: "original-root"}}
			})
			var toolCleanup *workerToolCleanupError
			if !errors.As(err, &toolCleanup) {
				t.Fatalf("missing unsettled owner cleanup: %v", err)
			}
			unlock, err := store.AcquireRunLock(w.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			original := errors.New("owned cleanup publication directory sync failed")
			current := original
			writes, syncs, identityCalls, cleanupCalls := 0, 0, 0, 0
			store.beforePersist = func(got string) {
				if got != w.RunID {
					t.Fatalf("resource recovery republished another run: %s", got)
				}
				writes++
			}
			store.syncDirectory = func(path string) error {
				syncs++
				if current != nil {
					return current
				}
				return syncStoreDirectory(path)
			}
			t.Cleanup(func() { store.beforePersist = nil; store.syncDirectory = nil })
			identity := func(got string) (string, error) {
				identityCalls++
				if got != root {
					t.Fatalf("resource root changed: %q", got)
				}
				return "original-root", nil
			}
			cleanupErr := errors.New("same owned resource cleanup failure")
			clean := func(got, run, request, call string) error {
				cleanupCalls++
				if got != root || run != w.RunID || request != "original" || call != "unknown" {
					t.Fatal("cleanup used a different execution owner")
				}
				if cleanupCompleted {
					return nil
				}
				return cleanupErr
			}
			_, err = a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
			if !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) || writes != 1 || syncs != 1 {
				t.Fatalf("resource publication did not expose its original sync failure: %v writes=%d syncs=%d", err, writes, syncs)
			}
			published, err := store.Load(w.RunID)
			wantCleanup := "uncertain"
			if cleanupCompleted {
				wantCleanup = "completed"
			}
			if err != nil || published.Actions[0].Status != "uncertain" || published.WorkerSettlement.CleanupStatus != wantCleanup {
				t.Fatalf("failed directory sync hid the published resource state: %+v %v", published.WorkerSettlement, err)
			}
			current = errors.New("later confirmation still fails")
			for range 4 {
				_, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean)
				if !errors.Is(err, original) || !errors.Is(err, current) || !errors.Is(err, ErrSnapshotPublished) {
					t.Fatalf("unchanged observation swallowed the original pending sync error: %v", err)
				}
			}
			if writes != 1 || syncs != 5 || identityCalls != cleanupCalls || !cleanupCompleted && cleanupCalls != 5 || cleanupCompleted && cleanupCalls != 1 {
				t.Fatalf("same observation was rewritten or verification skipped: writes=%d syncs=%d identity=%d cleanup=%d", writes, syncs, identityCalls, cleanupCalls)
			}
			current = nil
			if _, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				if _, err := a.reconcileExecResourcesWithIdentityLocked(w.RunID, identity, clean); err != nil {
					t.Fatal(err)
				}
			}
			wantCalls := 10
			if cleanupCompleted {
				wantCalls = 1
			}
			after, err := store.Load(w.RunID)
			if err != nil || writes != 1 || syncs != 6 || cleanupCalls != wantCalls || identityCalls != wantCalls || valueHash(published) != valueHash(after) || after.Actions[0].Result != nil || !after.Actions[0].FinishedAt.IsZero() || len(after.Requests)+len(after.Evidence) != 0 {
				t.Fatalf("sync confirmation republished or replayed unknown execution: writes=%d syncs=%d calls=%d/%d err=%v", writes, syncs, identityCalls, cleanupCalls, err)
			}
		})
	}
}

func TestExecRecoveryPublicCheckpointsRetainPublishedSyncFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux resource root identity observations")
	}
	for _, entry := range []string{"checkpoint", "exec_resources", "recover_workers"} {
		t.Run(entry, func(t *testing.T) {
			a, store, id, workers := workerWaitFixture(t, "json", 1)
			w := workers[0]
			root := filepath.Join(t.TempDir(), "retired-root")
			err := settlementOperation(t, a, store, id, w, func(s *Snapshot) {
				s.Run.Status = StatusWaitingTool
				s.Actions = []Action{{RequestID: "original", CallID: "unknown", Name: "exec", Adapter: "exec", Status: "started", ResourceOwner: worker.ResourceOwner(w.RunID, "original", "unknown"), ResourceRoot: root, ResourceRootIdentity: "original-root"}}
			})
			var toolCleanup *workerToolCleanupError
			if !errors.As(err, &toolCleanup) {
				t.Fatalf("missing unsettled resource owner: %v", err)
			}
			recover := func() error {
				switch entry {
				case "checkpoint":
					return a.reconcileWorkerSettlements(id)
				case "exec_resources":
					return a.RecoverExecResources()
				default:
					_, err := a.RecoverWorkers(id)
					return err
				}
			}
			original := errors.New("public recovery child publication sync failure")
			failing := true
			writes, syncs := 0, 0
			store.beforePersist = func(string) { writes++ }
			store.syncDirectory = func(path string) error {
				syncs++
				if failing {
					return original
				}
				return syncStoreDirectory(path)
			}
			t.Cleanup(func() { store.beforePersist = nil; store.syncDirectory = nil })
			if err := recover(); !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) || writes != 1 {
				t.Fatalf("resource publication failure was not observable: %v writes=%d", err, writes)
			}
			published, err := store.Load(w.RunID)
			if err != nil || published.WorkerSettlement.CleanupStatus != "uncertain" {
				t.Fatalf("resource failure did not retain the uncertain visit: %+v %v", published.WorkerSettlement, err)
			}
			for range 4 {
				if err := recover(); !errors.Is(err, original) || !errors.Is(err, ErrSnapshotPublished) {
					t.Fatalf("public no-change recovery hid pending durability: %v", err)
				}
			}
			failing = false
			if err := recover(); err != nil {
				t.Fatal(err)
			}
			confirmed := syncs
			for range 4 {
				if err := recover(); err != nil {
					t.Fatal(err)
				}
			}
			after, err := store.Load(w.RunID)
			if err != nil || writes != 1 || syncs != confirmed || valueHash(published) != valueHash(after) || after.Actions[0].Status != "uncertain" || after.Actions[0].Result != nil || !after.Actions[0].FinishedAt.IsZero() || len(after.Requests)+len(after.Evidence) != 0 {
				t.Fatalf("confirmed no-change recovery kept writing or replayed work: writes=%d syncs=%d err=%v", writes, syncs, err)
			}
			// A later real identity observation must still be consumed after the
			// directory error clears, rather than cached as a settled visit.
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := recover(); err != nil {
				t.Fatal(err)
			}
			after, err = store.Load(w.RunID)
			if err != nil || writes != 2 || after.Actions[0].ResourceCleanupError == published.Actions[0].ResourceCleanupError || after.Actions[0].Status != "uncertain" || after.WorkerSettlement.Visit != w.Visit {
				t.Fatalf("later owner identity change did not recover on the same visit: writes=%d err=%v", writes, err)
			}
		})
	}
}
