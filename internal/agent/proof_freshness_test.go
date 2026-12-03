package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func TestCleanupProbeExpiresAfterMutationWithMatchingStdout(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, mutationOutput := range []string{"clean", "dirty"} {
			t.Run(backend+"/"+mutationOutput, func(t *testing.T) {
				ctx := context.Background()
				target := filepath.Join(t.TempDir(), "cleanup-target")
				quoted := "'" + strings.ReplaceAll(filepath.ToSlash(target), "'", "'\"'\"'") + "'"
				probe := "if test ! -e " + quoted + "; then printf clean; else printf dirty; fi"
				mutation := "printf changed > " + quoted + " && printf " + mutationOutput
				cleanup := "rm -f " + quoted + " && printf clean"
				calls := []ToolCall{}
				for _, step := range []struct{ id, command string }{{"probe", probe}, {"mutation", mutation}, {"cleanup", cleanup}, {"fresh", probe}} {
					calls = append(calls, ToolCall{ID: step.id, Name: "exec", Arguments: fmt.Sprintf(`{"command":%q}`, step.command)})
				}
				a, store := responsibilityAgent(t, backend, manualProvider(calls...))
				id := createTestRun(t, a)
				r := VerificationRequirement{ID: "cleanup", Description: "target absent after work", Category: "cleanup", Predicate: EvidencePredicate{Kind: "equals", Value: "clean"}}
				if _, err := a.SetVerificationRequirements(id, []VerificationRequirement{r}); err != nil {
					t.Fatal(err)
				}
				waitTestRun(t, a, id)
				execute := func(callID, command string) Snapshot {
					t.Helper()
					s, err := a.executeCommand(ctx, id, callID, execShellArgv(command))
					if err != nil {
						t.Fatal(err)
					}
					action := s.Actions[len(s.Actions)-1]
					if action.Result == nil {
						t.Fatal("execution lost its result")
					}
					expected := "clean"
					if command == mutation {
						expected = mutationOutput
					}
					if output, ok := verifiedOutput(&s, action.Result.EvidenceID); !ok || output != expected {
						t.Fatalf("expected verified stdout %q, got %q verified=%v", expected, output, ok)
					}
					return s
				}
				s := execute("probe", probe)
				oldID := s.Actions[len(s.Actions)-1].Result.EvidenceID
				s, err := a.CheckEvidence(ctx, id, r.ID, []string{oldID})
				if err != nil {
					t.Fatal(err)
				}
				if check := latestCheck(&s, r.ID); check == nil || check.Status != "pass" {
					t.Fatalf("original cleanup probe did not pass: %+v", s.Checks)
				}
				status, pauseReason, requests := s.Run.Status, s.Run.PauseReason, len(s.Requests)
				mutated := execute("mutation", mutation)
				mutationID := mutated.Actions[len(mutated.Actions)-1].Result.EvidenceID
				if content, err := os.ReadFile(target); err != nil || string(content) != "changed" {
					t.Fatalf("mutation did not change the target: %q %v", content, err)
				}
				s, err = store.Load(id)
				if err != nil {
					t.Fatal(err)
				}
				if check := latestCheck(&s, r.ID); check == nil || check.Status != "unknown" {
					t.Fatalf("saved cleanup check survived later mutation with identical stdout: %+v", s.Checks)
				}
				if s.Run.Status != status || s.Run.PauseReason != pauseReason || len(s.Requests) != requests {
					t.Fatalf("stale cleanup check changed scheduling: run=%+v requests=%d", s.Run, len(s.Requests))
				}
				s, err = a.CheckEvidence(ctx, id, r.ID, []string{oldID, mutationID})
				if err != nil || latestCheck(&s, r.ID) == nil || latestCheck(&s, r.ID).Status != "unknown" {
					t.Fatalf("combined old probe and later mutation waived freshness: checks=%+v err=%v", s.Checks, err)
				}
				execute("cleanup", cleanup)
				s = execute("fresh", probe)
				freshID := s.Actions[len(s.Actions)-1].Result.EvidenceID
				status = s.Run.Status
				s, err = a.CheckEvidence(ctx, id, r.ID, []string{freshID})
				if err != nil {
					t.Fatal(err)
				}
				if check := latestCheck(&s, r.ID); check == nil || check.Status != "pass" || len(s.Checks) != 3 || s.Checks[0].Status != "unknown" || s.Checks[1].Status != "unknown" {
					t.Fatalf("fresh probe did not pass independently of stale check: %+v", s.Checks)
				}
				if s.Run.Status != status || s.Run.PauseReason != pauseReason || len(s.Requests) != requests {
					t.Fatalf("freshness assessment changed scheduling: run=%+v requests=%d", s.Run, len(s.Requests))
				}
			})
		}
	}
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
	// A cleanup receipt must observe the state after the retained visit settles.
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
	s, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if workerUnsettled(&s, s.Workers[0]) || s.Workers[0].SettledVisit == nil || *s.Workers[0].SettledVisit != w.Visit {
		t.Fatal("fixture did not settle the original visit")
	}
	check(old, "unknown")
	check(read(fresh), "pass")
}
