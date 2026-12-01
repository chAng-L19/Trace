package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"trace/internal/agent"
)

type shutdownBlockedProvider struct {
	entered, cancelled, release chan struct{}
	once                        sync.Once
}

func (p *shutdownBlockedProvider) Complete(ctx context.Context, _ agent.ModelRequest) (agent.ModelResponse, error) {
	p.once.Do(func() { close(p.entered) })
	<-ctx.Done()
	close(p.cancelled)
	<-p.release
	return agent.ModelResponse{}, ctx.Err()
}

func TestCLIShutdownKeepsSQLiteUntilWorkerSettlement(t *testing.T) {
	root := t.TempDir()
	initial, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = initial.Close(); err != nil {
		t.Fatal(err)
	}
	if err = agent.MigrateStoreToSQLite(root); err != nil {
		t.Fatal(err)
	}
	store, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	provider := &shutdownBlockedProvider{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(provider.release) })
	runner, err := agent.New(store, provider, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		release()
		if err := runner.CloseMCP(); err != nil {
			t.Error(err)
		}
	}()
	created, err := runner.Create("persist cancelled worker settlement")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runner.SetPlan(created.Run.ID, []agent.PlanTask{{ID: "work", Goal: "wait for cancellation"}}); err != nil {
		t.Fatal(err)
	}
	worker, err := runner.DispatchTask(context.Background(), created.Run.ID, "work")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not enter provider")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- closeCLIResources(ctx, runner, store) }()
	select {
	case <-provider.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel worker")
	}
	cancel()
	select {
	case err = <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown ignored cancelled allowance")
	}
	if !errors.Is(err, context.Canceled) || !runner.HasActiveWorkers() {
		t.Fatalf("unfinished shutdown: active=%v err=%v", runner.HasActiveWorkers(), err)
	}
	if _, err = store.Observe(created.Run.ID); err != nil {
		t.Fatalf("SQLite closed before worker release: %v", err)
	}
	release()
	if err = closeCLIResources(context.Background(), runner, store); err != nil {
		t.Fatal(err)
	}
	if runner.HasActiveWorkers() {
		t.Fatal("closed SQLite while worker active")
	}
	if _, err = store.Observe(created.Run.ID); err == nil {
		t.Fatal("successful shutdown left SQLite open")
	}
	reopened, err := agent.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	settled, err := reopened.Load(worker.RunID)
	if err != nil || settled.WorkerSettlement == nil || settled.WorkerSettlement.Visit != worker.Visit || settled.WorkerSettlement.CleanupStatus != "completed" {
		t.Fatalf("worker settlement was lost before SQLite close: %+v err=%v", settled.WorkerSettlement, err)
	}
}
