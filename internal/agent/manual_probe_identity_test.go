package agent

import (
	"context"
	"slices"
	"testing"
)

func TestManualExecProbeBindsActualArgv(t *testing.T) {
	ctx := context.Background()
	for _, backend := range []string{"json", "sqlite"} {
		for _, mode := range []string{"manual-match", "manual-override", "manual-extra-arg", "manual-timeout-mismatch", "automatic"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				call := ToolCall{ID: "probe", Name: "exec", Arguments: `{ "command": "printf observed" }`}
				if mode == "manual-timeout-mismatch" || mode == "automatic" {
					call.Arguments = `{"command":"printf observed","timeout_seconds":5}`
				}
				// Keep a sibling pending: manual completion must not start another provider turn.
				hold := ToolCall{ID: "hold", Name: "read", Arguments: `{"path":"unused"}`}
				a, store := responsibilityAgent(t, backend, manualProvider(call, hold))
				r := VerificationRequirement{ID: "goal", Category: "goal", Description: "exact probe", ToolID: "exec", ArgumentsHash: promptHash(call.Arguments), Predicate: EvidencePredicate{Kind: "equals", Value: "observed"}}
				cleanup := r
				cleanup.ID, cleanup.Category = "cleanup", "cleanup"
				run, err := a.CreateConfigured("check exact probe", RunConfiguration{Requirements: []VerificationRequirement{r, cleanup}, Exec: &ExecConfig{TimeoutSeconds: 30}})
				if err != nil {
					t.Fatal(err)
				}
				id := run.Run.ID
				waitTestRun(t, a, id)
				argv := execShellArgv("printf observed")
				if mode == "manual-override" {
					argv = execShellArgv("printf %s observed") // same stdout, different command
				} else if mode == "manual-extra-arg" {
					argv = append(argv, "other-argv-zero")
				}
				if mode == "automatic" {
					_, err = a.executePendingTool(ctx, id, call)
				} else {
					_, err = a.ExecuteTool(ctx, id, call.ID, argv)
				}
				if err != nil {
					t.Fatal(err)
				}
				s, err := store.Load(id)
				if err != nil || len(s.Actions) != 1 || s.Actions[0].Result == nil || pendingToolCalls(&s)[hold.ID] != hold {
					t.Fatalf("lost action, receipt or pending sibling: %+v %v", s.Actions, err)
				}
				action := s.Actions[0]
				if action.Arguments != call.Arguments || !slices.Equal(action.Command, argv) || !actionMatchesResponse(&s, action) {
					t.Fatalf("model arguments or executed argv changed: %+v", action)
				}
				evidence := action.Result.EvidenceID
				if out, ok := verifiedOutput(&s, evidence); !ok || out != "observed" {
					t.Fatalf("lost actual stdout: %q verified=%v", out, ok)
				}
				want := "pass"
				if mode == "manual-override" || mode == "manual-extra-arg" || mode == "manual-timeout-mismatch" {
					want = "unknown"
					if floor := cleanupFreshnessFloor(&s); floor == 0 || floor < actionStartSequence(&s, action) {
						t.Fatal("overridden command was excluded as a cleanup probe")
					}
					withoutHash := s
					withoutHash.Requirements = append([]VerificationRequirement(nil), s.Requirements...)
					withoutHash.Requirements[1].ArgumentsHash = ""
					if floor := cleanupFreshnessFloor(&withoutHash); floor < actionStartSequence(&s, action) {
						t.Fatal("empty requirement hash matched unknown manual execution identity")
					}
				}
				for _, req := range []VerificationRequirement{r, cleanup} {
					s, err = a.CheckEvidence(ctx, id, req.ID, []string{evidence})
					if err != nil {
						t.Fatal(err)
					}
					if c := latestCheck(&s, req.ID); c == nil || c.Status != want {
						t.Fatalf("%s: want %s, got %+v", req.ID, want, c)
					}
				}
			})
		}
	}
}

func TestDelegatedManualExecCannotExportDeclaredProbeHash(t *testing.T) {
	// The settlement fixture runs `printf delegated-original-proof` as manual argv.
	// The provider declares another shell command with identical visible output.
	declared := `{"command":"printf %s delegated-original-proof"}`
	a, store := responsibilityAgent(t, "sqlite", manualProvider(
		ToolCall{ID: "goal", Name: "exec", Arguments: declared},
		ToolCall{ID: "cleanup", Name: "exec", Arguments: `{"command":"printf clean"}`},
	))
	requirements := delegatedRequirements()
	requirements[0].ArgumentsHash = promptHash(declared)
	root, err := a.CreateConfigured("check delegated command identity", RunConfiguration{Requirements: requirements})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetPlan(root.Run.ID, []PlanTask{{ID: "work", Goal: "collect observations"}}); err != nil {
		t.Fatal(err)
	}
	f := delegatedFixtureSettle(t, a, store, root.Run.ID, "work", false)
	s, err := a.CheckEvidence(context.Background(), f.root, requirements[0].ID, []string{f.qualified(0)})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := delegatedObservationFor(&s, f.qualified(0))
	if !ok || o.Output != delegatedProof || o.ArgumentsHash != "" {
		t.Fatalf("delegated projection lost actual stdout or exported an unexecuted identity: %+v", o)
	}
	if c := latestCheck(&s, requirements[0].ID); c == nil || c.Status != "unknown" {
		t.Fatalf("delegated override accepted: %+v", c)
	}
}
