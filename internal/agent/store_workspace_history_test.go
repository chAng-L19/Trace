package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWorkspaceSourceRoutingSkipsDisplayHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap Snapshot
	}{
		{"plan", Snapshot{Plan: PlanState{Tasks: []PlanTask{{ID: "task"}}}}},
		{"assets", Snapshot{Assets: []Asset{{}}}},
		{"workers", Snapshot{Workers: []AgentWorker{{}}}},
		{"evidence", Snapshot{Evidence: []Evidence{{}}}},
		{"chains", Snapshot{EvidenceChains: []EvidenceChain{{}}}},
		{"references", Snapshot{EvidenceChainRefs: []EvidenceChainReference{{}}}},
		{"requirements", Snapshot{Requirements: []VerificationRequirement{{}}}},
		{"checks", Snapshot{Checks: []VerificationCheck{{}}}},
		{"findings", Snapshot{Findings: []Finding{{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := activityCacheStore(t, "json")
			defer s.Close()
			snap := tc.snap
			snap.Run.ID = "source"
			snap.Messages = []Message{{ID: "m", Content: "display payload"}}
			snap.Requests = []ModelRequest{{ID: "r"}}
			snap.Actions = []Action{{RequestID: "r", CallID: "call"}}
			snap.Responses = []ResponseRecord{{RequestID: "r"}}
			addEvent(&snap, "model_stream", "history", nil)
			if err := s.saveLocked(snap); err != nil {
				t.Fatal(err)
			}
			cold, _, err := s.indexedWorkspace(snap.Run.ID, true)
			if !errors.Is(err, errWorkspaceSources) || cold.Messages != nil || cold.Requests != nil || cold.Events != nil {
				t.Fatalf("cold read did not select Load before projection: %v", err)
			}
			v, err := s.viewFields(snap.Run.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.ReleaseEventView(snap.Run.ID)
			held, err := v.workspaceSnapshot()
			if !errors.Is(err, errWorkspaceSources) || held.Messages != nil || held.Requests != nil || held.Events != nil || v.workspaceBase.data != nil || v.workspaceBase.messages != nil || v.workspaceBase.requests != nil {
				t.Fatalf("held read populated a discarded display base: %v", err)
			}
		})
	}
}

func TestWorkspaceSourceHintFollowsExternalReplacement(t *testing.T) {
	reader := activityCacheStore(t, "json")
	defer reader.Close()
	writer, err := NewStore(reader.root)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	const id = "replacement"
	release := reader.HoldEventView(id)
	defer release()
	for _, tc := range []struct {
		title  string
		assets []Asset
	}{
		{"initial", nil},
		{"with source", []Asset{{ID: "asset"}}},
		{"source removed", nil},
	} {
		snap := Snapshot{Run: Run{ID: id, Title: tc.title}, Assets: tc.assets, Evidence: []Evidence{}}
		if err := writer.saveLocked(snap); err != nil {
			t.Fatal(err)
		}
		v, err := reader.viewFields(id, true)
		if err != nil {
			t.Fatal(err)
		}
		got, err := v.workspaceSnapshot()
		if err != nil && !errors.Is(err, errWorkspaceSources) {
			t.Fatal(err)
		}
		if errors.Is(err, errWorkspaceSources) != (len(tc.assets) > 0) {
			t.Fatalf("stale display source route at %q: err=%v", tc.title, err)
		}
		if err == nil && got.Run.Title != tc.title {
			t.Fatalf("stale display base at %q: title=%q", tc.title, got.Run.Title)
		}
		public, err := reader.Workspace(id)
		if err != nil || public.Run.Title != tc.title {
			t.Fatalf("workspace did not load authoritative title %q: title=%q, err=%v", tc.title, public.Run.Title, err)
		}
	}
}

func TestWorkspaceStaleIndexStillRevokesEvidence(t *testing.T) {
	s := activityCacheStore(t, "json")
	defer s.Close()
	created, err := s.Create("stale index", "", "")
	if err != nil {
		t.Fatal(err)
	}
	id := created.Run.ID
	path := filepath.Join(s.root, id+".display")
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	created.Evidence = []Evidence{{ID: "lost", Verification: "verified"}}
	if err := s.saveLocked(created); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	if _, indexed, err := s.indexedWorkspace(id, true); err != nil || indexed {
		t.Fatalf("accepted previous generation's display index: %v", err)
	}
	got, err := s.Workspace(id)
	if err != nil || len(got.Evidence) != 1 || got.Evidence[0].Verification == "verified" {
		t.Fatalf("stale display index hid source invalidation: %v", err)
	}
}

func TestWorkspaceHeldSourceRechecksArtifactAndPersistsRevocation(t *testing.T) {
	_, store, original, ref := catalogFixture(t)
	id := original.Run.ID
	release := store.HoldEventView(id)
	defer release()
	first, err := store.Workspace(id)
	if err != nil {
		t.Fatal(err)
	}
	if first.Evidence[0].Verification != "verified" || len(first.Requests) != len(original.Requests) || !reflect.DeepEqual(first.Actions, original.Actions) {
		t.Fatal("workspace lost verified evidence or execution history")
	}
	if err := os.Remove(filepath.Join(store.root, "artifacts", ref.Hash)); err != nil {
		t.Fatal(err)
	}
	next, err := store.WorkspaceMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if next.Evidence[0].Verification == "verified" || next.Run.EventSeq <= first.Run.EventSeq {
		t.Fatal("unchanged snapshot hid loss of the backing artifact")
	}
	persisted, err := store.loadRawLocked(id)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Evidence[0].Verification == "verified" || persisted.Run.EventSeq != next.Run.EventSeq || !reflect.DeepEqual(persisted.Requests, original.Requests) || persisted.Prompt != original.Prompt {
		t.Fatal("revocation or full request history missing from committed snapshot")
	}
}

func TestWorkspaceSourceKeepsLegacyRequestBoundaries(t *testing.T) {
	for _, storage := range []string{"inline", "cas"} {
		t.Run(storage, func(t *testing.T) {
			s := activityCacheStore(t, "json")
			defer s.Close()
			const id = "legacy"
			snap := Snapshot{
				Run:    Run{ID: id, Status: StatusCreated},
				Assets: []Asset{{ID: "asset"}},
				Messages: []Message{
					{ID: "q1", Role: "user"}, {ID: "a1", Role: "assistant", Content: "same"},
					{ID: "q2", Role: "user"}, {ID: "a2", Role: "assistant", Content: "same"},
				},
				Requests: []ModelRequest{
					{ID: "one", Messages: []Message{{ID: "q1"}}, ContextManifest: &ContextManifest{Parts: []ContextManifestPart{{ID: "q1"}}}},
					{ID: "two", Messages: []Message{{ID: "q2"}, {ID: "q1"}}},
				},
				Responses: []ResponseRecord{
					{RequestID: "one", Response: ModelResponse{Content: "same"}},
					{RequestID: "two", Response: ModelResponse{Content: "same"}},
				},
			}
			refreshResult(&snap)
			if storage == "inline" {
				raw, err := json.Marshal(snap)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.root, id+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := s.saveLocked(snap); err != nil {
				t.Fatal(err)
			}
			for _, read := range []func(string) (Snapshot, error){s.Workspace, s.WorkspaceMessages} {
				got, err := read(id)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Requests) != 2 || len(got.Messages) != 4 || len(got.Responses) != 2 {
					t.Fatal("incomplete conversation ledger")
				}
				for i, want := range snap.Requests {
					r := got.Requests[i]
					if r.ID != want.ID || len(r.Messages) != len(want.Messages) || !reflect.DeepEqual(r.ContextManifest, want.ContextManifest) {
						t.Fatalf("missing boundary or request metadata for %s", want.ID)
					}
					for j, message := range want.Messages {
						if r.Messages[j].ID != message.ID {
							t.Fatalf("request %s message %d: got %q want %q", r.ID, j, r.Messages[j].ID, message.ID)
						}
					}
				}
			}
			if storage == "cas" {
				dir := filepath.Join(s.root, "request_messages", id)
				files, err := os.ReadDir(dir)
				if err != nil || len(files) == 0 {
					t.Fatalf("missing request history fixture: %v", err)
				}
				if err := os.Remove(filepath.Join(dir, files[0].Name())); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Workspace(id); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing request CAS went undetected: %v", err)
				}
			}
		})
	}
}

func TestWorkspaceBaseDetachesHistoryAcrossTelemetry(t *testing.T) {
	snap := Snapshot{
		Run:         Run{ID: "session"},
		SearchUsage: map[string]SearchSourceUsage{"source": {Requests: 3}},
		Messages: []Message{{
			ID: "m", Role: "assistant", Content: "long conversation body",
			Attachments: []InputAttachment{{Name: "report"}}, ToolCalls: []ToolCall{{ID: "call"}},
		}},
		Requests: []ModelRequest{{
			ID: "r", Messages: []Message{{ID: "m", Content: "inline history"}},
			MessageRefs: []string{"ref"}, Tools: []ToolDefinition{{Type: "function"}},
			SystemPrefix: &SystemPrefixPin{Bytes: 11}, Price: &ModelPrice{Model: "model"},
			ToolMetrics: &ToolRequestMetrics{SchemaCount: 2},
			ContextManifest: &ContextManifest{
				Parts: []ContextManifestPart{{ID: "part"}}, Sections: []ContextManifestSection{{Name: "section"}},
				Omissions: []ContextOmission{{ID: "omitted"}},
			},
		}},
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	v := &storedView{}
	if err := v.retainSnapshot(raw); err != nil {
		t.Fatal(err)
	}
	snap.Requests[0].Messages = []Message{{ID: "m"}}
	snap.Requests[0].Tools = nil
	for n := 0; n < 3; n++ {
		got, err := v.workspaceSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Messages, snap.Messages) || !reflect.DeepEqual(got.Requests, snap.Requests) || got.SearchUsage["source"].Requests != 3 || got.Run.EventSeq != n {
			t.Fatalf("history or current Run changed at generation %d", n)
		}
		if bytes.Contains(v.workspaceBase.data, []byte("long conversation body")) || bytes.Contains(v.workspaceBase.data, []byte("context_manifest")) {
			t.Fatal("cached JSON still duplicates messages or request manifests")
		}
		got.Messages[0].Content = "changed"
		got.Messages[0].Attachments[0].Name = "changed"
		got.Messages[0].ToolCalls[0].ID = "changed"
		delete(got.SearchUsage, "source")
		r := &got.Requests[0]
		r.Messages[0].ID = "changed"
		r.MessageRefs[0] = "changed"
		r.SystemPrefix.Bytes++
		r.Price.Model = "changed"
		r.ToolMetrics.SchemaCount++
		r.ContextManifest.Parts[0].ID = "changed"
		r.ContextManifest.Sections[0].Name = "changed"
		r.ContextManifest.Omissions[0].ID = "changed"
		v, _, err = buildAppendedEvents(snap.Run.ID, v, []Event{{Type: "frame"}})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkWorkspaceHeldHistory(b *testing.B) {
	snap := Snapshot{Run: Run{ID: "history"}}
	body := strings.Repeat("x", 8192)
	for i := 0; i < 512; i++ {
		snap.Messages = append(snap.Messages, Message{Role: "user", Content: body})
		snap.Requests = append(snap.Requests, ModelRequest{MessageRefs: make([]string, i+1)})
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		b.Fatal(err)
	}
	v := &storedView{}
	if err := v.retainSnapshot(raw); err != nil {
		b.Fatal(err)
	}
	if _, err := v.workspaceSnapshot(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		got, err := v.workspaceSnapshot()
		if err != nil || len(got.Requests) != len(snap.Requests) {
			b.Fatalf("incomplete request history: %v", err)
		}
	}
}
