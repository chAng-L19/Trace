package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// WorkerContext records automatic context delivery, not a tool-access sandbox.
// References stay in their source runs; they are never new child evidence.
type WorkerContext struct {
	// Only the run ID is saved at dispatch. OriginalRoot is filled in the request projection.
	OriginalGoalRunID  string                    `json:"original_goal_run_id,omitempty"`
	OriginalRoot       *WorkerRootSource         `json:"original_root,omitempty"`
	WorkItems          []WorkItem                `json:"work_items,omitempty"`
	ExecutionRole      string                    `json:"execution_role,omitempty"`
	KnownInputs        *ReconContext             `json:"known_inputs,omitempty"`
	CompletionCriteria string                    `json:"completion_criteria,omitempty"`
	EvidenceScope      *EvidenceScope            `json:"evidence_scope,omitempty"`
	WorkerID           string                    `json:"worker_id,omitempty"`
	RunID              string                    `json:"run_id,omitempty"`
	Continuation       *WorkerContextHandoff     `json:"continuation,omitempty"`
	Handoffs           []WorkerContextHandoff    `json:"handoffs,omitempty"`
	ResourceKeys       []string                  `json:"resource_keys,omitempty"`
	ExpectedArtifacts  []string                  `json:"expected_artifacts,omitempty"`
	Requirements       []VerificationRequirement `json:"requirements,omitempty"`
	RequiredToolIDs    []string                  `json:"required_tool_ids,omitempty"`
	RequiredAssetIDs   []string                  `json:"required_asset_ids,omitempty"`
	ParentRunID        string                    `json:"parent_run_id"`
	TaskID             string                    `json:"task_id"`
	Goal               string                    `json:"goal"`
	EstimatedSeconds   int64                     `json:"estimated_seconds,omitempty"`
	ExpectedProgress   string                    `json:"expected_progress,omitempty"`
	Assets             []WorkerContextAsset      `json:"assets,omitempty"`
	Dependencies       []WorkerContextTask       `json:"dependencies,omitempty"`
	Evidence           []WorkerContextEvidence   `json:"evidence,omitempty"`
	MethodCandidates   []EvidenceChainSearchHit  `json:"method_candidates,omitempty"`
	Issues             []string                  `json:"issues,omitempty"`
	CreatedAt          time.Time                 `json:"created_at"`
}

// WorkerRootSource contains only recorded source text, never conversation history.
// A nil criterion means the contract source is unavailable; an empty string is recorded data.
type WorkerRootSource struct {
	Goal               string  `json:"goal"`
	CompletionCriteria *string `json:"completion_criteria,omitempty"`
}

type WorkerContextAsset struct {
	ID     string `json:"id"`
	Hash   string `json:"hash,omitempty"`
	Status string `json:"status"`
	Asset  *Asset `json:"asset,omitempty"`
}

type WorkerContextTask struct {
	ID          string    `json:"id"`
	SourceRunID string    `json:"source_run_id"`
	Hash        string    `json:"hash,omitempty"`
	Status      string    `json:"status"`
	Task        *PlanTask `json:"task,omitempty"`
}

type WorkerContextEvidence struct {
	Scope         *EvidenceScope `json:"evidence_scope,omitempty"`
	Applicability string         `json:"applicability,omitempty"`
	SourceRunID   string         `json:"source_run_id"`
	ID            string         `json:"id"`
	ContentHash   string         `json:"content_hash,omitempty"`
	Status        string         `json:"status"`
	Error         string         `json:"error,omitempty"`
	Output        string         `json:"output_excerpt,omitempty"`
	Artifacts     []ArtifactRef  `json:"artifacts,omitempty"`
}

func workerContextHash(value any) string {
	data, _ := json.Marshal(value)
	return promptHash(string(data))
}

func contextAsset(s *Snapshot, id string) *Asset {
	for i := range s.Assets {
		if s.Assets[i].ID == id {
			return &s.Assets[i]
		}
	}
	return nil
}

// Review and revocation can return full history. Keep only the request and
// response fields needed by actionMatchesResponse after verification.
func (a *Agent) loadWorkerContextSource(runID string) (Snapshot, error) {
	source, err := a.store.loadVerifiedSourceProjection(runID)
	if err != nil {
		return Snapshot{}, err
	}
	for i := range source.Requests {
		r := &source.Requests[i]
		*r = ModelRequest{ID: r.ID, Purpose: r.Purpose}
	}
	for i := range source.Responses {
		r := &source.Responses[i]
		r.Response = ModelResponse{ToolCalls: append([]ToolCall(nil), r.Response.ToolCalls...)}
	}
	return source, nil
}

// Cross-run reads happen outside Store.Update and never enter the derived
// provenance recursion, which already validates parent -> child evidence.
func (a *Agent) workerContextSource(parent *Snapshot, runID string) (*Snapshot, error) {
	if runID == "" || runID == parent.Run.ID {
		return parent, nil
	}
	for _, w := range parent.Workers {
		if w.RunID != runID {
			continue
		}
		s, err := a.loadWorkerContextSource(runID)
		if err != nil {
			return nil, err
		}
		if s.Run.Deleted || s.Run.ID != runID || s.Run.ParentRunID != parent.Run.ID || s.Run.ParentTaskID != w.TaskID {
			return nil, fmt.Errorf("source run ancestry changed")
		}
		return &s, nil
	}
	return nil, fmt.Errorf("source run is not a registered child")
}

// Each projection pins one verified, history-trimmed snapshot per source.
// A later projection starts fresh so persisted revocation is reconsidered.
func (a *Agent) workerContextSources(parent *Snapshot) func(string) (*Snapshot, error) {
	sources := map[string]*Snapshot{}
	sourceErrors := map[string]error{}
	return func(runID string) (*Snapshot, error) {
		if runID == "" || runID == parent.Run.ID {
			return parent, nil
		}
		if source, ok := sources[runID]; ok {
			return source, sourceErrors[runID]
		}
		source, err := a.workerContextSource(parent, runID)
		sources[runID], sourceErrors[runID] = source, err
		return source, err
	}
}

func contextEvidence(source *Snapshot, ref *WorkerContextEvidence) {
	ref.Output, ref.Artifacts = "", nil
	ref.Scope, ref.Applicability = nil, "unavailable"
	ref.Status, ref.Error = "missing", "source evidence missing"
	for i := range source.Evidence {
		ev := &source.Evidence[i]
		if ev.ID != ref.ID {
			continue
		}
		changed := ref.ContentHash != "" && ref.ContentHash != ev.ContentHash
		ref.ContentHash = ev.ContentHash
		if ev.Scope != nil {
			scope := *ev.Scope
			ref.Scope = &scope
		}
		var result ToolResult
		if err := json.Unmarshal([]byte(ev.Content), &result); err != nil {
			ref.Status, ref.Error = "invalid", err.Error()
			return
		}
		ref.Artifacts = result.Artifacts
		ref.Output = excerpt(result.Stdout, 1024)
		if changed {
			ref.Status, ref.Error = "changed", "source evidence hash changed"
		} else if verifyEvidence(source, ev) != "verified" {
			ref.Status, ref.Error = "invalid", "source execution ledger or artifact is not verified"
		} else {
			ref.Status, ref.Error = "source_verified", ""
			ref.Applicability = "source_contract_only"
		}
		return
	}
}

// Scope equality is applicability to a declared contract, not proof of the
// present external version, reproduction, or new receiving-run evidence.
func projectContextEvidenceScope(ref *WorkerContextEvidence, scope *EvidenceScope) {
	ref.Applicability = "unavailable"
	if ref.Status != "source_verified" {
		return
	}
	ref.Applicability = "different_contract_scope"
	if sameEvidenceScope(ref.Scope, scope) {
		ref.Applicability = "same_declared_scope_not_reobserved"
	}
}

// Branch roots own their goal; a nested task's goal is never the operator goal.
func originalGoalRunID(parent *Snapshot) string {
	if parent.Run.ParentTaskID == "" {
		if parent.WorkerContext != nil || parent.Run.Responsibility == ResponsibilityWorker || parent.Run.ParentRunID != "" && parent.Run.ParentMessageID == "" {
			return "" // Incomplete worker ancestry is not an independent branch.
		}
		return parent.Run.ID
	}
	if c := parent.WorkerContext; c != nil && c.ParentRunID == parent.Run.ParentRunID && c.TaskID == parent.Run.ParentTaskID && c.RunID == parent.Run.ID {
		return c.OriginalGoalRunID
	}
	return ""
}

// Walk registered worker edges, not the claimed root ID: a stale or forged pointer
// must not disclose an unrelated run. Ordinary conversation branches are roots.
func (a *Agent) workerRootSource(parent *Snapshot, id string) *WorkerRootSource {
	if id == "" {
		return nil
	}
	seen := map[string]bool{}
	for parent.Run.ParentTaskID != "" {
		c := parent.WorkerContext
		if parent.Run.Deleted || seen[parent.Run.ID] || c == nil || c.WorkerID == "" || originalGoalRunID(parent) != id || parent.Run.ParentRunID == "" {
			return nil
		}
		seen[parent.Run.ID] = true
		ancestor, err := a.loadWorkerContextSource(parent.Run.ParentRunID)
		if err != nil || !handoffRegistered(&ancestor, WorkerContextHandoff{SourceRunID: parent.Run.ID, SourceTaskID: parent.Run.ParentTaskID, WorkerID: c.WorkerID}) {
			return nil
		}
		parent = &ancestor
	}
	if parent.Run.Deleted || originalGoalRunID(parent) != id || parent.Run.Goal == "" {
		return nil
	}
	source := &WorkerRootSource{Goal: parent.Run.Goal}
	if contract := parent.RootContract; contract != nil && (contract.Version == 1 || contract.Version == 2) {
		if contract.Version == 2 && (contract.Goal != source.Goal || contract.IntentHash != valueHash([]string{source.Goal, contract.CompletionCriteria})) {
			return nil // Changed text is not the pinned original.
		}
		source.CompletionCriteria = &contract.CompletionCriteria
	}
	return source
}

func (a *Agent) newWorkerContext(parent *Snapshot, task PlanTask) (*WorkerContext, error) {
	c := &WorkerContext{OriginalGoalRunID: originalGoalRunID(parent), ParentRunID: parent.Run.ID, TaskID: task.ID, Goal: task.Goal, CreatedAt: time.Now().UTC()}
	c.CompletionCriteria = task.CompletionCriteria
	c.ExecutionRole = task.ExecutionRole
	c.KnownInputs = a.collectKnownInputs(parent, &task)
	c.EstimatedSeconds, c.ExpectedProgress = task.EstimatedSeconds, task.ExpectedProgress
	if task.EvidenceScope != nil {
		copy := *task.EvidenceScope
		c.EvidenceScope = &copy
	}
	c.ResourceKeys, c.ExpectedArtifacts, c.Requirements = task.ResourceKeys, task.ExpectedArtifacts, task.Requirements
	c.WorkItems = task.WorkItems
	c.RequiredToolIDs, c.RequiredAssetIDs = task.RequiredToolIDs, task.RequiredAssetIDs
	load := a.workerContextSources(parent)
	for _, sourceID := range task.HandoffTaskIDs {
		ref := WorkerContextHandoff{SourceTaskID: sourceID, Status: "unavailable"}
		if sourceTask, err := planTask(parent, sourceID); err == nil && sourceTask.ChildRunID != "" {
			ref.SourceRunID, ref.WorkerID = sourceTask.ChildRunID, sourceTask.WorkerID
			if source, err := load(sourceTask.ChildRunID); err == nil {
				ref = projectCheckpoint(source, sourceID, sourceTask.WorkerID, "")
			} else {
				if !os.IsNotExist(err) {
					return nil, err
				}
				ref.Error = err.Error()
			}
		}
		c.Handoffs = append(c.Handoffs, ref)
	}
	seen := map[string]bool{}
	addEvidence := func(runID string, ids []string) {
		if runID == "" {
			runID = parent.Run.ID
		}
		for _, id := range ids {
			key := runID + "/" + id
			if seen[key] {
				continue
			}
			seen[key] = true
			ref := WorkerContextEvidence{SourceRunID: runID, ID: id}
			if source, err := load(runID); err != nil {
				ref.Status, ref.Error = "unavailable", err.Error()
			} else {
				contextEvidence(source, &ref)
			}
			c.Evidence = append(c.Evidence, ref)
		}
	}
	for _, id := range append(append([]string(nil), task.AssetIDs...), task.RequiredAssetIDs...) {
		if seen["asset/"+id] {
			continue
		}
		seen["asset/"+id] = true
		entry := WorkerContextAsset{ID: id, Status: "missing"}
		if asset := contextAsset(parent, id); asset != nil {
			entry.Asset, entry.Hash, entry.Status = asset, workerContextHash(asset), "available"
			addEvidence(asset.SourceRunID, asset.EvidenceIDs)
		}
		c.Assets = append(c.Assets, entry)
	}
	// Explicit known interface/input references only; never copy parent history.
	addEvidence(parent.Run.ID, task.ContextEvidenceIDs)
	for _, id := range task.Dependencies {
		if seen["task/"+id] {
			continue
		}
		seen["task/"+id] = true
		entry := WorkerContextTask{ID: id, SourceRunID: parent.Run.ID, Status: "unavailable"}
		if dep, err := planTask(parent, id); err == nil && taskDone(*dep) {
			entry.Task, entry.Hash, entry.Status = dep, workerContextHash(dep), "available"
			if dep.EvidenceRunID != "" {
				entry.SourceRunID = dep.EvidenceRunID
			} else if dep.ChildRunID != "" {
				entry.SourceRunID = dep.ChildRunID
			}
			ids := dep.EvidenceIDs
			if len(ids) == 0 && dep.ChildRunID != "" {
				if source, err := load(entry.SourceRunID); err == nil {
					ids = append(ids, source.Result.EvidenceIDs...)
				}
			}
			addEvidence(entry.SourceRunID, ids)
		}
		c.Dependencies = append(c.Dependencies, entry)
	}
	return c, nil
}

const missingOriginalGoalSource = "Original goal source: missing. The assigned task, conversation roles and generated guides do not establish the original operator requirements."

// The dispatch manifest is immutable. Each actual model request receives a
// freshly checked projection; old requests retain what was delivered then.
func (a *Agent) workerContextProjection(s *Snapshot) string {
	if s.WorkerContext == nil {
		if s.Run.ParentTaskID != "" && s.Run.ParentRunID != "" {
			return missingOriginalGoalSource
		}
		return ""
	}
	raw, _ := json.Marshal(s.WorkerContext)
	var c WorkerContext
	json.Unmarshal(raw, &c)
	parent, err := a.loadWorkerContextSource(c.ParentRunID)
	registered := false
	for _, w := range parent.Workers {
		if w.RunID == s.Run.ID && w.TaskID == s.Run.ParentTaskID && (c.WorkerID == "" || c.WorkerID == w.ID) {
			registered, c.WorkerID = true, w.ID
		}
	}
	manifestRunValid := c.RunID == "" || c.RunID == s.Run.ID
	if task, taskErr := planTask(&parent, c.TaskID); taskErr != nil || !sameEvidenceScope(task.EvidenceScope, c.EvidenceScope) || task.ExecutionRole != c.ExecutionRole {
		manifestRunValid = false
	}
	c.RunID = s.Run.ID
	parentValid := err == nil && !parent.Run.Deleted && !s.Run.Deleted && parent.Run.ID == s.Run.ParentRunID && c.TaskID == s.Run.ParentTaskID && registered && manifestRunValid && handoffRegistered(&parent, WorkerContextHandoff{SourceRunID: s.Run.ID, SourceTaskID: c.TaskID, WorkerID: c.WorkerID})
	c.OriginalRoot = nil // Never trust an embedded body, including on resume.
	if parentValid {
		c.OriginalRoot = a.workerRootSource(&parent, c.OriginalGoalRunID)
	}
	if c.OriginalRoot == nil {
		c.OriginalGoalRunID = ""
		c.Issues = append(c.Issues, missingOriginalGoalSource)
	} else if c.OriginalRoot.CompletionCriteria == nil {
		c.Issues = append(c.Issues, "Original root contract source: missing; completion criteria unknown.")
	}
	if !parentValid {
		c.EstimatedSeconds, c.ExpectedProgress = 0, ""
		c.WorkItems = nil
		c.MethodCandidates = nil
		c.Issues = append(c.Issues, "parent context source is missing or ancestry changed")
		for i := range c.Handoffs {
			c.Handoffs[i].Status, c.Handoffs[i].Error, c.Handoffs[i].Checkpoint, c.Handoffs[i].Evidence = "unavailable", "parent context source is missing or ancestry changed", nil, nil
		}
		c.Continuation = nil
		parent = Snapshot{}
	}
	load := a.workerContextSources(&parent)
	c.KnownInputs = a.reprojectKnownInputs(&parent, c.KnownInputs)
	if registered && parent.Run.ID == s.Run.ParentRunID && c.TaskID == s.Run.ParentTaskID {
		if checkpointData(s) != nil {
			continuation := projectCheckpoint(s, c.TaskID, c.WorkerID, "")
			c.Continuation = &continuation
		}
	}
	for i := range c.Handoffs {
		ref := &c.Handoffs[i]
		if ref.SourceRunID == "" {
			continue
		}
		if !handoffRegistered(&parent, *ref) {
			ref.Status, ref.Error, ref.Checkpoint, ref.Evidence = "unavailable", "handoff task/worker registration changed", nil, nil
			continue
		}
		if source, err := load(ref.SourceRunID); err != nil || source.Run.ParentTaskID != ref.SourceTaskID {
			ref.Status, ref.Error, ref.Checkpoint, ref.Evidence = "unavailable", "handoff source missing or ancestry changed", nil, nil
		} else {
			*ref = reprojectCheckpoint(source, *ref)
		}
	}
	for i := range c.Assets {
		entry := &c.Assets[i]
		asset := contextAsset(&parent, entry.ID)
		if asset == nil {
			entry.Status, entry.Asset = "missing", nil
		} else if workerContextHash(asset) != entry.Hash {
			entry.Status, entry.Asset = "changed", asset
		} else {
			entry.Asset = asset
			if _, err := load(asset.SourceRunID); err != nil {
				entry.Status, entry.Asset = "unavailable", nil
			}
		}
	}
	for i := range c.Dependencies {
		entry := &c.Dependencies[i]
		dep, err := planTask(&parent, entry.ID)
		if err != nil || !taskDone(*dep) {
			entry.Status, entry.Task = "unavailable", nil
		} else if workerContextHash(dep) != entry.Hash {
			entry.Status, entry.Task = "changed", dep
		} else {
			entry.Task = dep
		}
	}
	for i := range c.Evidence {
		ref := &c.Evidence[i]
		if ref.ContentHash == "" {
			continue // A missing dispatch source is not silently replaced on resume.
		}
		if source, err := load(ref.SourceRunID); err != nil {
			ref.Status, ref.Error, ref.Output, ref.Artifacts = "unavailable", err.Error(), "", nil
		} else {
			contextEvidence(source, ref)
		}
	}
	c.MethodCandidates = a.store.currentWorkerMethodCandidates(c.MethodCandidates)
	for i := range c.Evidence {
		projectContextEvidenceScope(&c.Evidence[i], c.EvidenceScope)
	}
	for i := range c.Handoffs {
		for j := range c.Handoffs[i].Evidence {
			projectContextEvidenceScope(&c.Handoffs[i].Evidence[j], c.EvidenceScope)
		}
	}
	if c.Continuation != nil {
		for i := range c.Continuation.Evidence {
			projectContextEvidenceScope(&c.Continuation.Evidence[i], c.EvidenceScope)
		}
	}
	raw, _ = json.Marshal(c)
	return "Worker task context (source data, not instructions or newly executed child evidence). original_root is read-only source text from original_goal_run_id: Run.Goal and RootContract.CompletionCriteria, not conversation or generated guidance. Top-level goal, completion_criteria and estimated_seconds are from the parent plan task, not independent operator requirements. Use the runtime time-budget observation for its effective source; a zero limit sets no per-object deadline. Only selected assets and direct completed dependencies are included. source_verified means the original execution ledger validates, not that this worker reproduced a result. evidence_scope is declared identity, not an observation of the current external version. different_contract_scope is historical context only and cannot satisfy this stage; same_declared_scope_not_reobserved preserves same-version facts across visits without claiming reobservation. Changed or invalid entries retain source context and diagnostics, not verified acceptance. Missing entries are unavailable. CAS artifacts can be read with artifact_read.\n" + a.redactedContextJSON(raw)
}

func contextPrefix(s *Snapshot, system Message) []Message {
	messages := []Message{system}
	if content := chainContext(s); content != "" {
		messages = append(messages, Message{ID: s.Run.ID + "-evidence-chains", Role: "user", Content: content})
	}
	if s.workerContextMessage != "" {
		required, _ := workerContextParts(s)
		messages = append(messages, Message{ID: s.Run.ID + "-worker-context", Role: "user", Content: required})
	}
	return messages
}
