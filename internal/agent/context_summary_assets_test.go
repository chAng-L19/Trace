package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSemanticSummaryAssetsKeepProtocolEvidenceLists(t *testing.T) {
	a, store, original, _ := catalogFixture(t)
	id := original.Run.ID
	evidence := original.Evidence[0].ID
	if output, ok := verifiedOutput(&original, evidence); !ok || !strings.Contains(output, "flag{verified}") {
		t.Fatal("fixture evidence has no verified source")
	}
	// Each value must exceed the shared body budget: a smaller first value
	// may legitimately survive intact even when later assets are clipped.
	businessBody := strings.Repeat("ordinary-business-body ", 120)
	if len(businessBody) <= summaryToolBodyBytes {
		t.Fatalf("business body must exceed the shared budget: bytes=%d budget=%d", len(businessBody), summaryToolBodyBytes)
	}
	for i := 0; i < 4; i++ {
		_, err := a.UpsertAsset(id, Asset{ID: fmt.Sprintf("ordinary-%d", i), Kind: "document", Value: businessBody})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := a.UpsertAsset(id, Asset{ID: "verified-last", Kind: "finding", Value: "verified observation", Coverage: "verified", Predicate: "flag{verified}", EvidenceIDs: []string{evidence}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.RelateAssets(id, AssetRelation{From: "verified-last", To: "ordinary-0", Kind: "derived-from", EvidenceIDs: []string{evidence}})
	if err != nil {
		t.Fatal(err)
	}
	call := ToolCall{ID: "read-assets", Name: "assets", Arguments: "{}"}
	start := len(original.Messages)
	_, err = store.Update(id, func(s *Snapshot) error {
		s.Run.Status = StatusWaitingTool
		s.Prompt = "fixture"
		s.Run.Context = ContextConfig{WindowTokens: 6500, OutputReserve: 500, KeepRecentTokens: 100}
		s.Messages = append(s.Messages, Message{Role: "user", Content: "retain exact evidence associations"}, Message{Role: "assistant", ToolCalls: []ToolCall{call}})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.executeBuiltin(context.Background(), id, call)
	if err != nil || s.Actions[len(s.Actions)-1].Result.ExitCode != 0 {
		t.Fatalf("real assets builtin: %v", err)
	}
	result := *s.Actions[len(s.Actions)-1].Result
	if result.Stdout == "" || len(result.Artifacts) != 0 || len(result.Stdout) < 6000 || len(result.Stdout) >= artifactThreshold {
		t.Fatal("assets fixture must remain inline with enough business body to exhaust the budget")
	}
	s, err = store.Update(id, func(s *Snapshot) error {
		s.Messages = append(s.Messages, Message{Role: "user", Content: "next"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ledger := string(mustSummaryJSON(t, s.Messages)) + string(mustSummaryJSON(t, s.Actions))
	// Match the same protocol call in normal and incremental summary paths.
	view := s
	view.Messages = append([]Message(nil), s.Messages[start:]...)
	_, _, _, err = projectSemanticContextMode(&view, nil, "", true)
	var plan *summaryNeeded
	if !errors.As(err, &plan) || len(plan.record.SourceMessageIDs) != 3 || EstimateContextTokens(plan.messages, nil) > 6000 {
		t.Fatalf("assets call/result group cannot advance intact: %v", err)
	}
	target := len(s.Messages) - 1
	incremental, cut := summaryInput(&s, "previous summary", start, []int{target}, target, 6000)
	if cut != target {
		t.Fatal("incremental assets group did not advance")
	}
	for _, summary := range []struct {
		name string
		text string
	}{
		{"normal", plan.messages[1].Content},
		{"incremental", incremental[1].Content},
	} {
		t.Run(summary.name, func(t *testing.T) {
			if !strings.Contains(summary.text, evidence) {
				t.Errorf("assets summary lost exact evidence reference %q", evidence)
			}
			if !strings.Contains(summary.text, "[call read-assets assets]") {
				t.Error("assets summary lost the assets call identity")
			}
			if !strings.Contains(summary.text, "tool_call_id=read-assets") {
				t.Error("assets summary lost the tool result call identity")
			}
			if strings.Contains(summary.text, businessBody) {
				t.Errorf("assets summary kept an entire over-budget business body: bytes=%d budget=%d", len(businessBody), summaryToolBodyBytes)
			}
		})
	}
	var value any
	if err := decodeToolJSON(mustSummaryJSON(t, result), &value); err != nil {
		t.Fatal(err)
	}
	summaryAssetsReferences(value)
	budget := 0
	projected, keep := summaryResultValue(value, "", &budget, false)
	var actual struct {
		Stdout struct {
			Assets    []Asset         `json:"assets"`
			Relations []AssetRelation `json:"relations"`
		} `json:"stdout"`
	}
	if err := json.Unmarshal(mustSummaryJSON(t, projected), &actual); err != nil || !keep {
		t.Fatalf("projected protocol: %v", err)
	}
	var found bool
	for _, asset := range actual.Stdout.Assets {
		if asset.ID == "verified-last" {
			found = asset.Coverage == "verified" && len(asset.EvidenceIDs) == 1 && asset.EvidenceIDs[0] == evidence
		}
	}
	if !found || len(actual.Stdout.Relations) != 1 || actual.Stdout.Relations[0].From != "verified-last" || actual.Stdout.Relations[0].To != "ordinary-0" || len(actual.Stdout.Relations[0].EvidenceIDs) != 1 || actual.Stdout.Relations[0].EvidenceIDs[0] != evidence {
		t.Fatal("zero body budget lost exact asset/relation evidence associations")
	}
	// Identical bytes from an ordinary tool, or an unrelated *_ids field,
	// cannot acquire assets protocol privileges by their spelling/shape.
	for _, field := range []string{"evidence_ids", "business_ids"} {
		var ordinary any
		if err := decodeToolJSON([]byte(`{"`+field+`":["ordinary-business-token"]}`), &ordinary); err != nil {
			t.Fatal(err)
		}
		budget := 0
		if _, keep := summaryResultValue(ordinary, "", &budget, false); keep {
			t.Fatal("ordinary ID-named array gained protocol retention")
		}
	}
	var ordinaryResult any
	if err := decodeToolJSON(mustSummaryJSON(t, result), &ordinaryResult); err != nil {
		t.Fatal(err)
	}
	budget = 0
	ordinaryView, _ := summaryResultValue(ordinaryResult, "", &budget, false)
	if strings.Contains(string(mustSummaryJSON(t, ordinaryView)), `"evidence_ids"`) {
		t.Fatal("ordinary tool result acquired assets protocol privileges")
	}
	persisted, err := store.Load(id)
	if err != nil || ledger != string(mustSummaryJSON(t, s.Messages))+string(mustSummaryJSON(t, s.Actions)) || ledger != string(mustSummaryJSON(t, persisted.Messages))+string(mustSummaryJSON(t, persisted.Actions)) {
		t.Fatal("summary altered the original assets receipt or source ledger")
	}
}
