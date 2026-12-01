package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"trace/internal/localtool"
	"trace/internal/mcp"
)

func TestReconPreparedBeforeModelAndNoUnneededCollection(t *testing.T) {
	var searches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searches.Add(1)
		t.Error("input-only task queried external source")
	}))
	defer server.Close()
	p := manualProvider()
	a, store := newTestAgent(t, p)
	if err := a.ConfigureSearchSources(map[string]SearchSourceConfig{"fofa": {Enabled: true, APIKey: "private-source-key", Email: "private-account-email", BaseURL: server.URL}}); err != nil {
		t.Fatal(err)
	}
	attachment, err := store.PutInputAttachment("input.txt", strings.NewReader("Known interface: /api/v2/items"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.CreateConfigured("Summarize the supplied text", RunConfiguration{CompletionCriteria: "concise answer"}, attachment)
	if err != nil || s.RootContract == nil || s.Recon == nil || s.Recon.RootContractHash != valueHash(s.RootContract) || len(s.Recon.Sources) != 1 {
		t.Fatalf("startup missing fixed root/inputs: %v %+v", err, s.Recon)
	}
	digest := s.Recon.Digest
	if _, err = a.Run(context.Background(), s.Run.ID); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) == 0 {
		t.Fatal("no actual model request")
	}
	text := ""
	for _, message := range p.requests[0].Messages {
		text += message.Content
	}
	if !strings.Contains(text, "Prepared inputs (source data)") || !strings.Contains(text, attachment.Hash) || strings.Contains(text, "private-source-key") || strings.Contains(text, "private-account-email") || searches.Load() != 0 {
		t.Fatal("actual first request lost known inputs or leaked credentials")
	}
	loaded, err := store.Load(s.Run.ID)
	if err != nil || loaded.Recon.Digest != digest {
		t.Fatal("unchanged inputs were recollected")
	}
}

func TestReconHandoffPinsSourcesAndInvalidatesChangedVersions(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	id := createTestRun(t, a)
	parent, err := a.UpsertAsset(id, Asset{ID: "interface", Kind: "api", Value: "https://user:secret@example.test/api/v2?token=private", Coverage: "discovered"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = a.UpsertAsset(id, Asset{ID: "unrelated", Kind: "file", Value: "unrelated-private-context", Coverage: "discovered"})
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{ID: "work", Goal: "use known interface", AssetIDs: []string{"interface"}, ExecutionRole: "worker", EvidenceScope: &EvidenceScope{ObjectID: "service", Version: "v2"}}
	manifest, err := a.newWorkerContext(&parent, task)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.KnownInputs == nil || manifest.KnownInputs.ObjectVersion.Version != "v2" || len(manifest.KnownInputs.Sources) != 1 || manifest.KnownInputs.Sources[0].Value != "https://example.test/api/v2" {
		t.Fatalf("minimal handoff: %+v", manifest.KnownInputs)
	}
	pinned := workerContextHash(manifest)
	parent, err = a.UpsertAsset(id, Asset{ID: "interface", Kind: "api", Value: "https://example.test/api/v3", Coverage: "discovered"})
	if err != nil {
		t.Fatal(err)
	}
	projection := a.reprojectKnownInputs(&parent, manifest.KnownInputs)
	if projection.Sources[0].Status != "changed" || projection.Sources[0].Value != "" || workerContextHash(manifest) != pinned {
		t.Fatal("changed source silently substituted or original manifest mutated")
	}
	if _, err = store.Update(id, func(s *Snapshot) error { a.prepareRecon(s); return nil }); err != nil {
		t.Fatal(err)
	}
	latest, _ := store.Load(id)
	if latest.Recon == nil || latest.Recon.Digest == parent.Recon.Digest {
		t.Fatal("source changes did not update root inventory")
	}
}

func TestReconRoleSelectionFrozenPrecedenceAndValidation(t *testing.T) {
	a, _ := newTestAgent(t, &OpenAIProvider{BaseURL: "https://models.invalid", Model: "base"})
	roles := RoleModels{Worker: &ModelSelection{Model: "worker"}, Recon: &ModelSelection{Model: "collector"}, StageRoutes: []ModelRoute{{Provider: "default", Model: "override"}}}
	if err := a.ConfigureModels(nil, roles); err != nil {
		t.Fatal(err)
	}
	root, err := a.Create("collect sources")
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{ID: "recon", Goal: "index existing sources", ExecutionRole: "recon"}
	if _, err = a.SetPlan(root.Run.ID, []PlanTask{task}); err != nil {
		t.Fatal(err)
	}
	claimed, err := a.ClaimTask(root.Run.ID, "recon", "collector-worker", 30)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Plan.Tasks[0].ModelBinding.Model != "collector" {
		t.Fatal("recon role ignored")
	}
	changed := task
	changed.ExecutionRole = "worker"
	if _, err = a.SetPlan(root.Run.ID, []PlanTask{changed}); err == nil {
		t.Fatal("started execution role changed")
	}
	if _, err = a.stageModelSelection(PlanTask{ID: "bad", ExecutionRole: "recon-ish"}); err == nil {
		t.Fatal("invalid role accepted")
	}
	explicit := task
	explicit.ModelSelection = &ModelSelection{Provider: "default", Model: "override"}
	selected, err := a.stageModelSelection(explicit)
	if err != nil || selected.Model != "override" {
		t.Fatal("allowed task override lost")
	}
	explicit.ModelBinding = selected
	if err = a.ConfigureModels(nil, RoleModels{Worker: &ModelSelection{Model: "new-worker"}, Recon: &ModelSelection{Model: "new-collector"}}); err != nil {
		t.Fatal(err)
	}
	restored, err := a.stageModelSelection(explicit)
	if err != nil || *restored != *selected {
		t.Fatal("saved binding lost to changed defaults/allowlist")
	}
	if err = a.ConfigureModels(nil, RoleModels{Worker: &ModelSelection{Model: "fallback"}}); err != nil {
		t.Fatal(err)
	}
	selected, err = a.stageModelSelection(task)
	if err != nil || selected.Model != "fallback" {
		t.Fatal("missing recon did not inherit worker")
	}
	if err = a.ConfigureModels(nil, RoleModels{}); err != nil {
		t.Fatal(err)
	}
	selected, err = a.stageModelSelection(task)
	if err != nil || selected.Model != "base" {
		t.Fatal("missing worker did not inherit provider")
	}
}

func TestReconRoleActuallyDispatchedToDedicatedModel(t *testing.T) {
	seen := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		model, _ := payload["model"].(string)
		seen <- model
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "input collection complete"}, "finish_reason": "stop"}}})
	}))
	defer server.Close()
	a, store := newTestAgent(t, &OpenAIProvider{BaseURL: server.URL, Model: "base"})
	if err := a.ConfigureModels(nil, RoleModels{Worker: &ModelSelection{Model: "worker"}, Recon: &ModelSelection{Model: "collector"}}); err != nil {
		t.Fatal(err)
	}
	root := createTestRun(t, a)
	if _, err := a.SetPlan(root, []PlanTask{{ID: "recon", Goal: "organize inputs", ExecutionRole: "recon"}}); err != nil {
		t.Fatal(err)
	}
	w, err := a.DispatchTask(context.Background(), root, "recon")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.WaitWorkers(context.Background(), root, 10); err != nil {
		t.Fatal(err)
	}
	child, err := store.Load(w.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if <-seen != "collector" || child.Run.ModelSelection.Model != "collector" || child.WorkerContext.ExecutionRole != "recon" || child.WorkerContext.KnownInputs == nil {
		t.Fatal("dispatch did not preserve actual role/model/inputs")
	}
}

func TestTaskCredentialProjectionPreservesEvidenceAndEnvReference(t *testing.T) {
	a, _ := newTestAgent(t, successProvider{})
	t.Setenv("TRACE_TASK_SECRET_ENVS", " HOSTED_TASK_TOKEN, ,UNSET_FIXTURE_TOKEN")
	t.Setenv("HOSTED_TASK_TOKEN", "hosted-credential")
	const secret = "fixture-\"<&\nlong"
	if err := a.AddLocalTools([]localtool.Manifest{{Name: "fixture", Command: "fixture", Env: map[string]string{
		"TASK_TOKEN": "fixture-", "TRACE_TASK_SECRET_SERVICE": secret, "PYTHONIOENCODING": "utf-8",
	}}}); err != nil {
		t.Fatal(err)
	}
	a.registry.SetMCPConfig("fixture", mcp.Config{Env: map[string]string{"API_KEY": "ab"}, Headers: map[string]string{"Authorization": "Bearer header-fixture"}})
	rawEvidence := "output: " + secret + " Bearer header-fixture header-fixture hosted-credential"
	ref := strings.Repeat("ab", 32)
	input := WorkerContext{Goal: "use ${TASK_TOKEN} in utf-8", Evidence: []WorkerContextEvidence{{ContentHash: ref, Output: rawEvidence}}}
	before := workerContextHash(input)
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var shown WorkerContext
	if err := json.Unmarshal([]byte(a.redactedContextJSON(raw)), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.Goal != input.Goal || len(shown.Evidence) != 1 || shown.Evidence[0].Output != "output: [redacted] [redacted] [redacted] [redacted]" || shown.Evidence[0].ContentHash != ref {
		t.Fatal("projection lost the environment reference, hash, or credential masking")
	}
	if workerContextHash(input) != before || input.Evidence[0].Output != rawEvidence {
		t.Fatal("projection mutated the pinned source")
	}
}

func TestRedactedRequestPreservesSourceAndHints(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	const secret = "fixture-\"<&\nkey"
	store.ConfigureReportSecrets([]string{secret})
	encoded, err := json.Marshal(map[string]string{secret: secret, "hint": "retain exact hint"})
	if err != nil {
		t.Fatal(err)
	}
	var tool ToolDefinition
	tool.Function.Name = "fixture"
	tool.Function.Description = secret
	tool.Function.Parameters = map[string]any{"description": secret}
	for _, purpose := range []string{"", "report_only", "summary", "evidence_review"} {
		request := ModelRequest{Purpose: purpose, Messages: []Message{{Role: "user", Content: "hint: " + string(encoded), Thinking: secret, Attachments: []InputAttachment{{Name: secret, Hash: promptHash(secret)}}, ToolCalls: []ToolCall{{ID: "call", Arguments: string(encoded)}}}}, Tools: []ToolDefinition{tool}}
		before := valueHash(request)
		view := a.redactModelRequest(request)
		m := view.Messages[0]
		var args map[string]string
		if err := json.Unmarshal([]byte(m.ToolCalls[0].Arguments), &args); err != nil {
			t.Fatal(err)
		}
		if args["[redacted]"] != "[redacted]" || args["hint"] != "retain exact hint" || !strings.Contains(m.Content, "retain exact hint") || !strings.Contains(m.Content, "[redacted]") || m.Thinking != "[redacted]" || m.Attachments[0].Name != "[redacted]" || m.Attachments[0].Hash != promptHash(secret) || view.Tools[0].Function.Description != "[redacted]" || view.Tools[0].Function.Parameters.(map[string]any)["description"] != "[redacted]" {
			t.Fatal("projected request lost a hint, digest or secret boundary")
		}
		if before != valueHash(request) || valueHash(view) != valueHash(a.redactModelRequest(view)) {
			t.Fatal("source mutation or non-idempotent projection")
		}
	}
	const unchanged = "  untouched hint: {\"x\":\"\\t\"}  \n"
	if a.redactConfiguredSecrets(unchanged) != unchanged {
		t.Fatal("no-match projection changed bytes")
	}
}

func TestReportReceiptMaskSurvivesKeyRotation(t *testing.T) {
	const secret = "fixture-credential-42"
	t.Setenv("TRACE_TASK_SECRET_ENVS", "")
	for _, backend := range []string{"json", "sqlite"} {
		for _, masked := range []bool{false, true} {
			name := "old-raw"
			if masked {
				name = "new-masked"
			}
			t.Run(backend+"/"+name, func(t *testing.T) {
				store, s := u7Store(t, backend)
				text := u7Text
				text.ZhCN += " hint: " + secret
				text.En += " hint: " + secret
				resultValidationSource(t, &s, "observed", "exec", "exec", "fixture observation: "+secret)
				resultValidationClaim(t, &s, Result{Status: "failed", Summary: text.ZhCN, EvidenceIDs: []string{"observed"}, ReproductionSteps: []string{"retained hint: " + secret}, Report: &text})
				source := valueHash(s.Messages)
				evidence := valueHash(s.Evidence)
				if masked {
					store.ConfigureReportSecrets([]string{secret})
				}
				if err := store.archiveReports(&s); err != nil {
					t.Fatal(err)
				}
				if len(s.Reports) != 1 {
					t.Fatal("expected single receipt")
				}
				r := s.Reports[0]
				pinned := valueHash(r)
				if err := store.savePreparedLocked(s); err != nil {
					t.Fatal(err)
				}
				if masked != (len(r.MaskSpans) > 0) || len(r.Files) != 2 || r.DocumentDigest != valueHash(text) {
					t.Fatal("unexpected receipt or document pin")
				}
				if masked {
					store.ConfigureReportSecrets([]string{"rotated-key"})
				} else {
					store.ConfigureReportSecrets([]string{secret})
				}
				if err := store.archiveReports(&s); err != nil || len(s.Reports) != 1 || valueHash(s.Reports[0]) != pinned {
					t.Fatalf("rotation revised the receipt: %v", err)
				}
				for _, ref := range r.Files {
					content := u7Read(t, store, ref.Hash)
					if !strings.Contains(content, "hint: ") || strings.Contains(content, secret) == masked || !strings.Contains(content, r.DocumentDigest) || !strings.Contains(content, r.SourceDigest) || !strings.Contains(content, s.Evidence[0].ContentHash) {
						t.Fatal("wrong pinned content")
					}
					if err := os.Remove(filepath.Join(store.root, "artifacts", ref.Hash)); err != nil {
						t.Fatal(err)
					}
				}
				if ok, err := store.RepairReportFiles(s.Run.ID); !ok || err != nil {
					t.Fatalf("pinned repair after rotation: %v", err)
				}
				for _, ref := range r.Files {
					content := u7Read(t, store, ref.Hash)
					if promptHash(content) != ref.Hash || int64(len(content)) != ref.Bytes {
						t.Fatal("repair changed pinned bytes")
					}
				}
				saved, err := store.loadRawLocked(s.Run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(saved.Reports) != 1 || valueHash(saved.Reports[0]) != pinned || valueHash(saved.Messages) != source || valueHash(saved.Evidence) != evidence {
					t.Fatal("repair rewrote source or receipt")
				}
			})
		}
	}
}

func TestLegacyReportRepairIgnoresNewlyConfiguredSecrets(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			store, s, original := legacyReportFormatFixture(t, backend)
			store.ConfigureReportSecrets([]string{"expected marker"})
			receipt := s.Reports[0]
			pin := valueHash(receipt)
			if !strings.Contains(original["en"], "expected marker") || receipt.MaskSpans != nil {
				t.Fatal("fixture lacks unmasked historical prose")
			}
			for _, r := range receipt.Files {
				if err := os.Remove(filepath.Join(store.root, "artifacts", r.Hash)); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := store.RepairReportFiles(s.Run.ID); err != nil || !ok {
				t.Fatalf("legacy repair: %v", err)
			}
			for lang, want := range original {
				_, got, err := store.ReportDocument(s.Run.ID, receipt.ID, lang)
				if err != nil || got != want {
					t.Fatalf("legacy %s byte mismatch: %v", lang, err)
				}
			}
			saved, err := store.loadRawLocked(s.Run.ID)
			if err != nil || len(saved.Reports) != 1 || valueHash(saved.Reports[0]) != pin {
				t.Fatal("legacy receipt rewritten")
			}
		})
	}
}

func TestHashNamedArgumentsAreNotCredentialExempt(t *testing.T) {
	a, store := newTestAgent(t, successProvider{})
	key := strings.Repeat("4a", 32)
	store.ConfigureReportSecrets([]string{key})
	pin := promptHash("original evidence")
	args, _ := json.Marshal(map[string]string{"sha256": key, "digest": key, "x_hash": key, "hash": key, "receipt": pin})
	r := ModelRequest{Messages: []Message{{Role: "assistant", ToolCalls: []ToolCall{{Arguments: string(args)}}}}}
	view := a.redactModelRequest(r)
	wire := view.Messages[0].ToolCalls[0].Arguments
	if strings.Contains(wire, key) || !strings.Contains(wire, pin) || r.Messages[0].ToolCalls[0].Arguments != string(args) {
		t.Fatal("untrusted JSON key escaped masking or changed source")
	}
}

func TestMaskedSystemPromptProviderRecovery(t *testing.T) {
	p := &modelRetryProvider{errors: []error{&ProviderHTTPError{StatusCode: 400, Body: "context_length_exceeded"}, nil, nil}, responses: []ModelResponse{{}, {Content: "Historical observations retained.", StopReason: "stop"}, {Content: "done", StopReason: "stop"}}}
	a, store := newTestAgent(t, p)
	id, _ := recoveryHistory(t, a, store)
	store.ConfigureReportSecrets([]string{"fixture system"})
	// Rotate after the first wire request but before admitting its recovery.
	p.onCall = func(n int) {
		if n == 1 {
			store.ConfigureReportSecrets([]string{"new-fixture-key"})
		}
	}
	s, err := a.Run(context.Background(), id)
	if err != nil || s.Run.Status != StatusCompleted || len(s.Requests) != 3 || s.Prompt != "fixture system" || len(s.Compactions) != 1 {
		t.Fatalf("masked recovery did not settle: %v", err)
	}
	for _, r := range s.Requests {
		if strings.Contains(r.Messages[0].Content, s.Prompt) {
			t.Fatal("raw system credential in archived request")
		}
	}
	first := s.Requests[0]
	if first.SystemPrefix == nil || first.SystemPrefix.Bytes != len("[redacted]") {
		t.Fatal("missing archived system prefix")
	}
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var restored ModelRequest
	if err = json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if _, ok := recoveryCatalog(&s, &restored); !ok {
		t.Fatal("archived prefix required retired configuration")
	}
	restored.SystemPrefix.Bytes++
	if _, ok := recoveryCatalog(&s, &restored); ok {
		t.Fatal("accepted changed prefix boundary")
	}
	restored.SystemPrefix.Bytes--
	restored.SystemPrefix.SourceHash = promptHash("different prompt")
	if _, ok := recoveryCatalog(&s, &restored); ok {
		t.Fatal("accepted changed source identity")
	}
	changed := s
	changed.Requests = []ModelRequest{restored}
	if _, ok := projectedSystemPrefix(&changed); ok {
		t.Fatal("corrupt prefix silently fell back to the original secret-bearing prompt")
	}
	if _, ok := recoveryCatalog(&s, &ModelRequest{Messages: []Message{{Role: "system", Content: "unrelated prefix"}}}); ok {
		t.Fatal("unrelated prompt accepted")
	}
}

func TestExtractiveProjectionMasksBeforeCut(t *testing.T) {
	key := "CUT_PRIVATE_" + strings.Repeat("x", 600)
	s := Snapshot{Prompt: "sys", Run: Run{ID: "cut", Context: ContextConfig{WindowTokens: 5000, OutputReserve: 500, CompactionMode: "projection"}}, projectionMask: contextRedactor([]string{key})}
	s.Messages = []Message{{Role: "user", Content: "retain hint"}, {Role: "assistant", Content: key + strings.Repeat(" tail", 1600)}, {Role: "user", Content: "latest"}}
	original := s.Messages[1].Content
	out, _, _, err := projectContext(&s, nil, "")
	if err != nil || len(s.Compactions) != 1 {
		t.Fatalf("no extractive compaction: %v", err)
	}
	summary := s.Compactions[0].Summary
	if strings.Contains(summary, "CUT_PRIVATE_") || !strings.Contains(summary, "[redacted]") || original != s.Messages[1].Content {
		t.Fatal("cut exposed prefix or mutated source")
	}
	wire, _ := json.Marshal(out)
	if !strings.Contains(string(wire), "retain hint") {
		t.Fatal("constraint disappeared")
	}
}

func TestRotatedNewReportMasksMultilineSource(t *testing.T) {
	t.Setenv("TRACE_TASK_SECRET_ENVS", "")
	const old = "private-A\nprivate-B\nprivate-C"
	const next = "replacement-key"
	store, s := u7Store(t, "json")
	store.ConfigureReportSecrets([]string{old})
	emit := func(text ReportText) {
		resultValidationClaim(t, &s, Result{Status: "failed", Summary: text.ZhCN, Report: &text, ReproductionSteps: []string{"keep hint: " + old}})
		if err := store.archiveReports(&s); err != nil {
			t.Fatal(err)
		}
	}
	text := u7Text
	emit(text)
	if len(s.Reports) != 1 {
		t.Fatal("missing first receipt")
	}
	pin := valueHash(s.Reports[0])
	if err := store.savePreparedLocked(s); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(store.root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	store = reopened
	s, err = store.loadRawLocked(s.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureReportSecrets([]string{next})
	text.En += " Version two: " + next
	text.ZhCN += " 新版本：" + next
	emit(text)
	if len(s.Reports) != 2 || valueHash(s.Reports[0]) != pin {
		t.Fatal("old receipt rewritten or new version missing")
	}
	for _, r := range s.Reports {
		for _, f := range r.Files {
			body := u7Read(t, store, f.Hash)
			if strings.Contains(body, "private-") || strings.Contains(body, next) || !strings.Contains(body, "keep hint: [redacted]") {
				t.Fatal("new rendering exposed a rotated or reindented value")
			}
		}
	}
}

func TestChildReportViewRequiresIssuedPinAfterRotation(t *testing.T) {
	a, store := newTestAgent(t, MockProvider{})
	parentID := createTestRun(t, a)
	const secret = "child-view-private"
	store.ConfigureReportSecrets([]string{secret})
	child, err := store.Create("retain hint: "+secret, "prompt", "hash")
	if err != nil {
		t.Fatal(err)
	}
	child.Run.ParentRunID = parentID
	child.Run.ParentTaskID = "task"
	if err := store.savePreparedLocked(child); err != nil {
		t.Fatal(err)
	}
	child, err = store.readReportSource(child.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := AgentWorker{RunID: child.Run.ID, TaskID: "task", ID: "worker", Visit: 1}
	r := a.storedChildReport(parentID, w, &child, "completed")
	_, view, ok := strings.Cut(r.ReportPath, "&view_sha256=")
	if !ok {
		t.Fatal("new fallback report lacks a display pin")
	}
	parent, err := store.loadRawLocked(parentID)
	if err != nil {
		t.Fatal(err)
	}
	parent.ChildReports = []ChildReport{r}
	if err := store.savePreparedLocked(parent); err != nil {
		t.Fatal(err)
	}
	store.ConfigureReportSecrets([]string{"replacement"})
	body, err := store.ChildReportVersion(child.Run.ID, r.SourceHash, view)
	if err != nil || strings.Contains(body, secret) || !strings.Contains(body, "retain hint: [redacted]") || promptHash(body) != view {
		t.Fatalf("fixed view not preserved: %v", err)
	}
	for _, v := range []string{"", strings.Repeat("a", 64)} {
		if _, err := store.ChildReportVersion(child.Run.ID, r.SourceHash, v); err == nil {
			t.Fatal("stripped/forged view pin accepted")
		}
	}
	// Previously issued links are a separate, immutable legacy export.
	parent.ChildReports[0].ReportPath = strings.Split(r.ReportPath, "&view_sha256=")[0]
	parent.ChildReports[0].ReportMask = nil
	if err := store.savePreparedLocked(parent); err != nil {
		t.Fatal(err)
	}
	legacy, err := store.ChildReportVersion(child.Run.ID, r.SourceHash, "")
	if err != nil || !strings.Contains(legacy, secret) {
		t.Fatalf("legacy receipt changed: %v", err)
	}
}
