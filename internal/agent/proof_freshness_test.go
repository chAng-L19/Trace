package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"trace/internal/localtool"
)

func TestFindingRetestBindsExecutionAdapterAndCommand(t *testing.T) {
	for _, tc := range []struct {
		name, adapter string
		command       []string
		want          bool
	}{
		{"same", "exec", []string{"sh", "-c", "printf 'observed-marker'"}, true},
		{"different-command", "exec", []string{"sh", "-c", "echo observed-marker"}, false},
		{"different-adapter", "local", []string{"sh", "-c", "printf 'observed-marker'"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, id, s := reviewProofFixture(t)
			if _, err := a.SubmitFinding(id, reviewProofFinding(s)); err != nil {
				t.Fatal(err)
			}
			name := "exec"
			if tc.adapter == "local" {
				manifest := localManifest(t, "echo")
				if err := a.AddLocalTools([]localtool.Manifest{manifest}); err != nil {
					t.Fatal(err)
				}
				name = manifest.StableID()
				if _, err := a.SelectTools(id, []string{name}, true); err != nil {
					t.Fatal(err)
				}
			}
			p := manualProvider(ToolCall{ID: "retest", Name: name, Arguments: `{}`})
			a.provider = p
			waitTestRun(t, a, id)
			if len(p.requests) != 1 || !responsibilityHasTool(p.requests[0], name) {
				t.Fatalf("retest tool %q missing from provider request", name)
			}
			// The adapter fixture intentionally returns identical output: routing
			// identity, not the marker alone, must decide whether this is a retest.
			s, err := a.executeAction(context.Background(), id, "retest", tc.adapter, tc.command, func() ToolResult { return ToolResult{Stdout: "observed-marker"} })
			if err != nil || len(s.Actions) != 2 || s.Actions[1].Adapter != tc.adapter || s.Actions[1].Result == nil || s.Actions[1].Result.Stdout != "observed-marker" {
				t.Fatalf("missing retest execution via %s: %+v %v", tc.adapter, s.Actions, err)
			}
			ids := []string{s.Actions[1].Result.EvidenceID}
			if _, err := evidenceReferences(&s, ids); err != nil {
				t.Fatalf("retest execution has no verified receipt: %v", err)
			}
			_, err = a.RetestFinding(id, "review-fixture", ids)
			if (err == nil) != tc.want || err != nil && !strings.Contains(err.Error(), "same arguments, adapter and command") {
				t.Fatalf("accepted=%t want=%t err=%v", err == nil, tc.want, err)
			}
		})
	}
}

func TestFindingProbeIdentityBindsRemoteRoute(t *testing.T) {
	original := Action{Name: "tool", Arguments: `{}`, Adapter: "mcp", ServerName: "one", RemoteName: "probe", RemoteMethod: "tools/call"}
	for _, change := range []func(*Action){
		func(a *Action) { a.Adapter = "local" }, func(a *Action) { a.ServerName = "two" }, func(a *Action) { a.RemoteName = "echo" }, func(a *Action) { a.RemoteMethod = "resources/read" }, func(a *Action) { a.LocalName = "different" },
	} {
		changed := original
		change(&changed)
		if findingProbeHash(original) == findingProbeHash(changed) {
			t.Fatal("probe route change did not change identity")
		}
	}
}

func cleanupProofFixture(t *testing.T) (*Agent, *Store, string) {
	t.Helper()
	a, store := newTestAgent(t, manualProvider(
		ToolCall{ID: "mutate", Name: "exec", Arguments: `{"command":"printf dirty"}`},
		ToolCall{ID: "probe", Name: "exec", Arguments: `{"command":"printf clean"}`},
		ToolCall{ID: "fresh", Name: "exec", Arguments: `{"command":"printf clean"}`},
	))
	id := createTestRun(t, a)
	r := VerificationRequirement{ID: "cleanup", Description: "target clean after executions settle", Category: "cleanup", ToolID: "exec", ArgumentsHash: promptHash(`{"command":"printf clean"}`), Predicate: EvidencePredicate{Kind: "equals", Value: "clean"}}
	if _, err := a.SetVerificationRequirements(id, []VerificationRequirement{r}); err != nil {
		t.Fatal(err)
	}
	waitTestRun(t, a, id)
	return a, store, id
}

func TestCleanupProbeMustStartAfterMutationSettles(t *testing.T) {
	a, store, id := cleanupProofFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.executeAction(context.Background(), id, "mutate", "exec", []string{"fixture-mutation"}, func() ToolResult { close(entered); <-release; return ToolResult{Stdout: "dirty"} })
		done <- err
	}()
	<-entered
	s, probeErr := a.executeCommand(context.Background(), id, "probe", execShellArgv("printf clean"))
	if probeErr != nil {
		close(release)
		<-done
		t.Fatal(probeErr)
	}
	probeID := s.Evidence[len(s.Evidence)-1].ID
	s, checkErr := a.CheckEvidence(context.Background(), id, "cleanup", []string{probeID})
	close(release)
	mutationErr := <-done
	if checkErr != nil || mutationErr != nil {
		t.Fatalf("check=%v mutation=%v", checkErr, mutationErr)
	}
	if latestCheck(&s, "cleanup").Status == "pass" {
		t.Fatal("probe passed while another mutation was active")
	}
	s, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if latestCheck(&s, "cleanup").Status == "pass" {
		t.Fatal("overlapping probe became valid after mutation settled")
	}
	s, err = a.executeCommand(context.Background(), id, "fresh", execShellArgv("printf clean"))
	if err != nil {
		t.Fatal(err)
	}
	s, err = a.CheckEvidence(context.Background(), id, "cleanup", []string{s.Evidence[len(s.Evidence)-1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if latestCheck(&s, "cleanup").Status != "pass" {
		t.Fatal("new probe after settlement did not pass")
	}
}

func TestCleanupRequiresProbeAfterWorkerSettlement(t *testing.T) {
	ctx := context.Background()
	a, store := newTestAgent(t, MockProvider{})
	id := createTestRun(t, a)
	ref, err := store.PutArtifact("fixture", []byte("clean"))
	if err != nil {
		t.Fatal(err)
	}
	// An immutable receipt lets us test when an observation counts without
	// granting an opaque command permission to run alongside a live owner.
	args := fmt.Sprintf(`{"hash":%q}`, ref.Hash)
	probe := ToolCall{ID: "probe", Name: "artifact_read", Arguments: args}
	fresh := ToolCall{ID: "fresh", Name: probe.Name, Arguments: args}
	a.provider = manualProvider(probe, fresh)
	r := VerificationRequirement{ID: "cleanup", Description: "read fixture receipt after worker settlement", Category: "cleanup", ToolID: probe.Name, ArgumentsHash: promptHash(args), Predicate: EvidencePredicate{Kind: "json_equals", Pointer: "/content", Expected: "clean"}}
	if _, err := a.SetVerificationRequirements(id, []VerificationRequirement{r}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPlan(id, capacityTasks(1)); err != nil {
		t.Fatal(err)
	}
	_, w := capacityFixtureChild(t, a, id, "0")
	waitTestRun(t, a, id)

	// Exercise a genuinely registered exec adapter with the same name and
	// cleanup arguments. Its name never makes this operation read-only.
	originalTool := a.registry.tools[probe.Name]
	executable := originalTool
	executable.Adapter = "exec"
	a.registry.tools[probe.Name] = executable
	_, err = a.executeAction(ctx, id, probe.ID, "exec", nil, func() ToolResult {
		t.Fatal("opaque action reached execution with an active Worker")
		return ToolResult{}
	})
	a.registry.tools[probe.Name] = originalTool
	var busy *ExecutionIsolationError
	if !errors.As(err, &busy) || busy.Owner != id+"/"+w.TaskID {
		t.Fatalf("want the registered Worker owner, got %v", err)
	}
	s, err := store.Load(id)
	if err != nil || len(s.Actions) != 0 || len(s.Evidence) != 0 {
		t.Fatalf("denied probe left an intent or receipt: %v", err)
	}

	read := func(call ToolCall) string {
		t.Helper()
		s, err := a.executeBuiltin(ctx, id, call)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range s.Actions {
			if action.CallID == call.ID && action.Adapter == "builtin" && action.Arguments == args && action.Result != nil {
				return action.Result.EvidenceID
			}
		}
		t.Fatalf("missing builtin receipt for %s", call.ID)
		return ""
	}
	check := func(evidenceID, want string) {
		t.Helper()
		s, err := a.CheckEvidence(ctx, id, r.ID, []string{evidenceID})
		if err != nil {
			t.Fatal(err)
		}
		if c := latestCheck(&s, r.ID); c == nil || c.Status != want {
			t.Fatalf("evidence %s: check=%+v, want %s", evidenceID, c, want)
		}
	}
	old := read(probe)
	check(old, "unknown")
	if err := settlementOperation(t, a, store, id, w, func(child *Snapshot) { child.Run.Status = StatusCompleted }); err != nil {
		t.Fatal(err)
	}
	s, err = store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if workerUnsettled(&s, s.Workers[0]) || s.Workers[0].SettledVisit == nil || *s.Workers[0].SettledVisit != w.Visit {
		t.Fatal("fixture did not settle the original visit")
	}
	check(old, "unknown")
	check(read(fresh), "pass")
}
