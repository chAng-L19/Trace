package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

type continuedModelProvider struct {
	rootRequest                    string
	entered, childStarted, release chan struct{}
}

func (p *continuedModelProvider) Complete(ctx context.Context, r ModelRequest) (ModelResponse, error) {
	if r.ID != p.rootRequest {
		select {
		case p.childStarted <- struct{}{}:
		default:
		}
		return (successProvider{}).Complete(ctx, r)
	}
	close(p.entered)
	select {
	case <-p.release:
		return ModelResponse{Content: "provider completed"}, nil
	case <-ctx.Done():
		return ModelResponse{}, ctx.Err()
	}
}

func TestContinuedDispatchRunsDuringProviderWait(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			p := &continuedModelProvider{rootRequest: "foreground-model", entered: make(chan struct{}), childStarted: make(chan struct{}, 1), release: make(chan struct{})}
			a, store := treeCapacityAgent(t, backend, p)
			root := createTestRun(t, a)
			if _, err := a.SetPlan(root, []PlanTask{{ID: "next", Goal: "independent saved-plan work"}}); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), root, "", true); err != nil {
				t.Fatal(err)
			}
			request := ModelRequest{ID: p.rootRequest}
			if _, err := store.Update(root, func(s *Snapshot) error {
				s.Run.Status = StatusRunning
				s.Requests = append(s.Requests, request)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			unlock, err := store.AcquireRunLock(root)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err, dispatchErr := a.completeConversation(ctx, root, request)
				done <- errors.Join(err, dispatchErr)
			}()
			<-p.entered
			select {
			case <-p.childStarted:
			case <-ctx.Done():
				close(p.release)
				<-done
				t.Fatal("continuous work waited for a foreground tool")
			}
			close(p.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, err := waitAllTestWorkers(a, ctx, root, 5); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSpecialProviderCallsDoNotStartBusinessDispatch(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, purpose := range []string{"evidence_review", "report_delivery", "context_summary"} {
			t.Run(backend+"/"+purpose, func(t *testing.T) {
				p := &continuedModelProvider{rootRequest: "special-model", entered: make(chan struct{}), childStarted: make(chan struct{}, 1), release: make(chan struct{})}
				a, store := treeCapacityAgent(t, backend, p)
				id := createTestRun(t, a)
				if _, err := a.SetPlan(id, []PlanTask{{ID: "next", Goal: "unrelated business work"}}); err != nil {
					t.Fatal(err)
				}
				if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
					t.Fatal(err)
				}
				request := ModelRequest{ID: p.rootRequest, Purpose: purpose}
				if _, err := store.Update(id, func(s *Snapshot) error {
					s.Run.Status = StatusRunning
					s.Requests = append(s.Requests, request)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				close(p.release)
				response, callErr, dispatchErr := a.completeConversation(context.Background(), id, request)
				if callErr != nil || dispatchErr != nil || response.Content != "provider completed" {
					t.Fatalf("special provider result: %+v %v %v", response, callErr, dispatchErr)
				}
				snapshot, err := store.Observe(id)
				if err != nil || len(snapshot.Workers) != 0 {
					t.Fatalf("special provider call dispatched business work: %+v %v", snapshot.Workers, err)
				}
			})
		}
	}
}

func TestDispatchDiagnosticDoesNotBecomeProviderFailure(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			a, store := treeCapacityAgent(t, backend, successProvider{})
			id := createTestRun(t, a)
			request := ModelRequest{ID: "accepted-provider-response"}
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Run.Status = StatusRunning
				s.Requests = append(s.Requests, request)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			retries := 0
			response := ModelResponse{Content: "provider succeeded"}
			snapshot, decision, err := a.settlePiResponse(context.Background(), id, request, response, nil, &retries, errors.New("fixture dispatch preparation error"))
			if err != nil || decision.retryDelay != 0 || retries != 0 || len(snapshot.Responses) != 1 || snapshot.Responses[0].Error != "" {
				t.Fatalf("dispatch diagnostic corrupted provider receipt: %+v %+v %v", snapshot.Responses, decision, err)
			}
			found := false
			for _, e := range snapshot.Events {
				if e.Type == "model_error" {
					t.Fatal("dispatch failure classified as model_error")
				}
				if e.Type == "worker_dispatch_error" {
					found = true
				}
			}
			if !found {
				t.Fatal("dispatch diagnostic was lost")
			}
		})
	}
}

func TestConversationDispatchParentCancellationRemainsControlOnly(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			p := &continuedModelProvider{rootRequest: "cancel-model", entered: make(chan struct{}), childStarted: make(chan struct{}, 1), release: make(chan struct{})}
			a, store := treeCapacityAgent(t, backend, p)
			id := createTestRun(t, a)
			if _, err := a.SetPlan(id, []PlanTask{{ID: "saved", Goal: "pending work"}}); err != nil {
				t.Fatal(err)
			}
			if err := a.setContinuedDispatch(context.Background(), id, "", true); err != nil {
				t.Fatal(err)
			}
			request := ModelRequest{ID: p.rootRequest}
			if _, err := store.Update(id, func(s *Snapshot) error {
				s.Run.Status = StatusRunning
				s.Requests = append(s.Requests, request)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, callErr, dispatchErr := a.completeConversation(ctx, id, request)
			if !errors.Is(callErr, context.Canceled) || dispatchErr != nil {
				t.Fatalf("parent cancel became dispatch failure: call=%v dispatch=%v", callErr, dispatchErr)
			}
		})
	}
}
