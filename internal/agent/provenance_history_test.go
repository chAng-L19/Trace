package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func provenanceHistoryFixture(t *testing.T, backend string) (*Store, Snapshot) {
	t.Helper()
	var store *Store
	if backend == "sqlite" {
		store = sqliteTestStore(t)
	} else {
		var err error
		store, err = NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
	}
	snap, err := store.Create("history projection", "prompt retained", "prompt-hash")
	if err != nil {
		t.Fatal(err)
	}
	var tool ToolDefinition
	if err = json.Unmarshal([]byte(`{"type":"function","function":{"name":"read","description":"schema retained","parameters":{"type":"object","properties":{"offset":{"const":9007199254740993}}}}}`), &tool); err != nil {
		t.Fatal(err)
	}
	message := Message{ID: "original", Role: "assistant", Content: strings.Repeat("history正文", 64), ToolCalls: []ToolCall{{ID: "call", Name: "read", Arguments: "{}"}}}
	for i, id := range []string{"first", "second"} {
		snap.Requests = append(snap.Requests, ModelRequest{ID: id, Purpose: "execute", Messages: []Message{message}, Tools: []ToolDefinition{tool}, ContextTokens: i + 1, ContextManifest: &ContextManifest{Parts: []ContextManifestPart{{Kind: "message", ID: strings.Repeat("manifest", 64)}}}})
	}
	snap.Messages = []Message{message}
	snap.Responses = []ResponseRecord{{RequestID: "first"}}
	unlock, err := store.acquireStoreLock()
	if err != nil {
		t.Fatal(err)
	}
	err = store.savePreparedLocked(snap)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	return store, snap
}

func TestProvenanceHistoryProjectionPreservesLedgersAndPublicHistory(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, original := provenanceHistoryFixture(t, backend)
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			projected, err := store.loadProvenanceSourceLocked(original.Run.ID)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			if len(projected.Requests) != 2 || projected.Requests[0].ID != "first" || projected.Requests[1].ContextTokens != 2 {
				t.Fatal("request identity was lost")
			}
			for _, request := range projected.Requests {
				if request.Messages != nil || request.Tools != nil || request.ContextManifest != nil || len(request.MessageRefs) != 1 {
					t.Fatal("provider history was materialized or CAS refs were lost")
				}
			}
			if !reflect.DeepEqual(projected.Messages, original.Messages) || !reflect.DeepEqual(projected.Responses, original.Responses) || projected.Prompt != original.Prompt {
				t.Fatal("execution/source ledgers changed")
			}
			loaded, err := store.Load(original.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(loaded.Requests, original.Requests) {
				t.Fatal("public Load lost full provider history or exact schema numbers")
			}
			loaded.Requests[0].Messages[0].ToolCalls[0].Name = "mutated"
			if loaded.Requests[1].Messages[0].ToolCalls[0].Name != "read" {
				t.Fatal("public request messages share mutable slices")
			}
		})
	}
}

func TestProvenanceHistoryProjectionRechecksCASBytes(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			view, err := store.loadProvenanceSourceLocked(snap.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			hash := view.Requests[0].MessageRefs[0]
			name := filepath.Join(store.root, "request_messages", snap.Run.ID, hash)
			raw, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			corrupted := bytes.Replace(raw, []byte("original"), []byte("tampered"), 1)
			if len(raw) != len(corrupted) || bytes.Equal(raw, corrupted) {
				t.Fatal("same-size mutation fixture failed")
			}
			if err = os.WriteFile(name, corrupted, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = store.loadProvenanceSourceLocked(snap.Run.ID); err == nil || !strings.Contains(err.Error(), "content hash mismatch") {
				t.Fatalf("later source read trusted changed CAS: %v", err)
			}
		})
	}
}

func TestProvenanceHistoryProjectionRevocationSavesCompleteHistory(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			snap.Plan.Tasks = []PlanTask{{ID: "invalid-proof", Goal: "proof", Status: "verified", SuccessContains: "missing", EvidenceIDs: []string{"absent"}}}
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if err = store.savePreparedLocked(snap); err != nil {
				t.Fatal(err)
			}
			verified, err := store.verifyProvenanceSourceLocked(snap.Run.ID, map[string]bool{}, commitSourceChanges)
			if err != nil {
				t.Fatal(err)
			}
			if verified.Plan.Tasks[0].Status == "verified" {
				t.Fatal("invalid derived proof was retained")
			}
			stored, err := store.loadRawLocked(snap.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored.Requests, snap.Requests) || !reflect.DeepEqual(stored.Messages, snap.Messages) {
				t.Fatal("revocation persisted a projected history")
			}
			sequence := stored.Run.EventSeq
			if _, err = store.verifyProvenanceSourceLocked(snap.Run.ID, map[string]bool{}, commitSourceChanges); err != nil {
				t.Fatal(err)
			}
			again, err := store.loadRawLocked(snap.Run.ID)
			if err != nil || again.Run.EventSeq != sequence {
				t.Fatalf("revocation was published twice: %v", err)
			}
		})
	}
}

func TestProvenanceRequestRetainsTypedValidation(t *testing.T) {
	for _, raw := range []string{
		`{"id":"r","messages":[{"role":17}]}`,
		`{"id":"r","tools":[{"function":{"name":17}}]}`,
		`{"id":"r","tools":[{"function":{"parameters":{"const":9007199254740993}}}]}`,
		`{"id":"r","messages":null,"tools":null}`,
		`{"id":"r","context_manifest":{"bytes":"invalid"}}`,
		`{"id":"r","context_manifest":{"parts":[{"bytes":false}]}}`,
		`{"id":"r","context_manifest":{"sections":[{"required":"true"}]}}`,
	} {
		var full, projected ModelRequest
		fullErr := json.Unmarshal([]byte(raw), &full)
		projectedErr := json.Unmarshal([]byte(raw), &provenanceRequest{&projected})
		if (fullErr == nil) != (projectedErr == nil) {
			t.Fatalf("typed validation differs for %s: full=%v projection=%v", raw, fullErr, projectedErr)
		}
	}
}

func TestProvenanceProjectionFallsBackForReviewInputs(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, snap := provenanceHistoryFixture(t, backend)
			reviewMessage := []Message{{Role: "system", Content: evidenceReviewerPrompt}, {Role: "user", Content: `{"subject":{},"subject_hash":"review-hash","references":[],"outputs":[]}`}}
			snap.Requests = append(snap.Requests, ModelRequest{ID: "review", Purpose: "evidence_review", Messages: reviewMessage})
			snap.Checks = []VerificationCheck{{RequirementID: "reviewed", Review: &EvidenceReview{RequestID: "review"}}}
			unlock, err := store.acquireStoreLock()
			if err != nil {
				t.Fatal(err)
			}
			if err = store.savePreparedLocked(snap); err != nil {
				unlock()
				t.Fatal(err)
			}
			loaded, err := store.verifyProvenanceSourceLocked(snap.Run.ID, map[string]bool{}, readSourceOnly)
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			if len(loaded.Requests) < 3 || !reflect.DeepEqual(loaded.Requests[2].Messages, reviewMessage) {
				t.Fatalf("review inputs were projected away: %+v", loaded.Requests[2])
			}
		})
	}
}

func TestProvenanceProjectionMatchesDuplicateFieldTypeErrors(t *testing.T) {
	cases := []string{
		`{"id":"r","messages":[{"role":17}],"messages":null}`,
		`{"id":"r","tools":[{"function":{"name":17}}],"TOOLS":[]}`,
		`{"id":"r","messages":null,"MESSAGES":[{"content":false}]}`,
		`{"id":"r","tools":[],"TOOLS":[{"function":{"description":42}}]}`,
	}
	for _, raw := range cases {
		var full, projected ModelRequest
		fullErr := json.Unmarshal([]byte(raw), &full)
		projectedErr := json.Unmarshal([]byte(raw), &provenanceRequest{&projected})
		if (fullErr == nil) != (projectedErr == nil) {
			t.Fatalf("duplicate-key validation differs for %s: full=%v projection=%v", raw, fullErr, projectedErr)
		}
	}
}
