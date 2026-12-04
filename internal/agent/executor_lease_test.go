package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExecutorLeaseActiveLifecycle(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, depth := range []string{"parent", "ancestor"} {
			for _, phase := range []string{"admission", "receipt"} {
				t.Run(backend+"/"+depth+"/"+phase, func(t *testing.T) {
					a, _, store, root, w := executorFixture(t, backend)
					t.Cleanup(func() {
						if err := a.CloseMCP(); err != nil {
							t.Error(err)
						}
					})
					operation := func(child *Agent, _ context.Context, id string) (Snapshot, error) {
						return store.Update(id, func(s *Snapshot) error {
							unlock, err := store.AcquireRunLock(id)
							if err == nil {
								unlock()
								return fmt.Errorf("test lifecycle has no child run lock")
							}
							if !errors.Is(err, ErrRunLockBusy) {
								return err
							}
							admitted, err := child.executorOwnershipLocked(s, false)
							if err != nil {
								return err
							}
							// Commit expiry and check ownership under one Store fence so
							// the heartbeat cannot renew between these two operations.
							parent, err := store.loadRawLocked(root)
							if err != nil {
								return err
							}
							parent.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
							if err := store.saveLocked(parent); err != nil {
								return err
							}
							if phase == "admission" {
								current, err := child.executorOwnershipLocked(s, false)
								if err != nil {
									return fmt.Errorf("same live visit rejected after heartbeat delay: %w", err)
								}
								if valueHash(current) != valueHash(admitted) {
									return fmt.Errorf("lease expiry changed executor identity")
								}
							} else {
								action := Action{CallID: "same-visit", Name: "exec", Adapter: "exec"}
								result := ToolResult{Stdout: "original external receipt", ExitCode: 0}
								child.revalidateExecutorOwnershipLocked(s, &action, admitted, &result)
								if result.OutcomeUncertain || action.ExecutorOwnershipError != "" || result.Stdout != "original external receipt" {
									return fmt.Errorf("heartbeat delay invalidated receipt: %+v %+v", action, result)
								}
							}
							s.Run.Status = StatusCompleted
							return nil
						})
					}
					unlock, err := store.AcquireRunLock(w.RunID)
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
					if depth == "ancestor" {
						leafOperation := operation
						operation = func(child *Agent, _ context.Context, id string) (Snapshot, error) {
							_, leaf := capacityFixtureChild(t, child, id, "nested")
							unlock, err := store.AcquireRunLock(leaf.RunID)
							if err != nil {
								return Snapshot{}, err
							}
							defer unlock()
							if _, err := child.runChildOperation(context.Background(), id, leaf, leafOperation); err != nil {
								return Snapshot{}, err
							}
							return store.Update(id, func(s *Snapshot) error { s.Run.Status = StatusCompleted; return nil })
						}
					}
					child, err := a.runChildOperation(context.Background(), root, w, operation)
					if err != nil {
						t.Fatal(err)
					}
					if child.WorkerSettlement == nil || !child.WorkerSettlement.matches(root, w) || child.WorkerSettlement.CleanupStatus != "completed" || child.WorkerSettlement.RunError != "" {
						t.Fatalf("same visit did not settle cleanly: %+v", child.WorkerSettlement)
					}
				})
			}
		}
	}
}

func TestExecutorLeaseActiveLifecycleBoundaries(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, change := range []string{"visit", "replaced", "uncertain", "worker_uncertain", "cleanup_uncertain", "paused", "child_paused", "cancelled", "no_lock", "unbound"} {
			t.Run(backend+"/"+change, func(t *testing.T) {
				a, _, store, root, w := executorFixture(t, backend)
				t.Cleanup(func() {
					cleanupErr, pendingErr := splitWorkerSettlementErrors(a.CloseMCP())
					if cleanupErr != nil {
						t.Error(cleanupErr)
					}
					// These fixtures deliberately prevent the old visit from settling.
					if pendingErr != nil && change != "visit" && change != "replaced" {
						t.Error(pendingErr)
					}
				})
				unlock, err := store.AcquireRunLock(w.RunID)
				if err != nil {
					t.Fatal(err)
				}
				release := sync.OnceFunc(unlock)
				defer release()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				checked := false
				var admissionErr, operationErr error
				_, err = a.runChildOperation(ctx, root, w, func(child *Agent, _ context.Context, id string) (Snapshot, error) {
					snap, updateErr := store.Update(id, func(s *Snapshot) error {
						parent, err := store.loadRawLocked(root)
						if err != nil {
							return err
						}
						parent.Plan.Tasks[0].LeaseUntil = time.Now().UTC().Add(-time.Minute)
						switch change {
						case "visit":
							parent.Workers[0].Visit++
						case "replaced":
							parent.Plan.Tasks[0].WorkerID = "replacement"
						case "uncertain":
							parent.Plan.Tasks[0].Status = "uncertain"
						case "worker_uncertain":
							parent.Workers[0].Status = "uncertain"
						case "cleanup_uncertain":
							parent.Workers[0].CleanupStatus = "uncertain"
						case "paused":
							parent.Run.Status = StatusPaused
						case "child_paused":
							s.Run.Status = StatusPaused
						case "cancelled":
							cancel()
						case "no_lock":
							release()
						case "unbound":
							unbound := *a
							unbound.workerRunID, unbound.workerVisit = id, w.Visit
							child = &unbound
						}
						if err := store.saveLocked(parent); err != nil {
							return err
						}
						_, admissionErr = child.executorOwnershipLocked(s, false)
						checked = true
						s.Run.Status = StatusCompleted
						return nil
					})
					operationErr = updateErr
					return snap, updateErr
				})
				if operationErr != nil || !checked {
					t.Fatalf("boundary check was not reached: operation=%v lifecycle=%v", operationErr, err)
				}
				if admissionErr == nil {
					t.Fatalf("expired executor admitted despite %s", change)
				}
				if change == "no_lock" || change == "unbound" || change == "cancelled" || change == "child_paused" {
					if !strings.Contains(admissionErr.Error(), "lease expired") {
						t.Fatalf("expiry misdiagnosed as identity change: %v", admissionErr)
					}
				}
				if err != nil {
					var pending *workerSettlementPendingError
					if (change != "visit" && change != "replaced") || !errors.As(err, &pending) {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
