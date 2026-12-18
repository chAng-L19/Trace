package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

type PlanTask struct {
	WorkItems []WorkItem      `json:"work_items,omitempty"`
	Continues []WorkReference `json:"continues,omitempty"`
	// Remaining is source-bound, server-owned work returned by this task.
	Remaining []RemainingWork `json:"remaining,omitempty"`
	// DispatchPhase distinguishes a reserved child from an admitted executor.
	DispatchPhase string `json:"dispatch_phase,omitempty"`
	// LocalExecution is server-owned: one task may reuse its live child executor.
	LocalExecution     bool     `json:"local_execution,omitempty"`
	LocalWorkerVisit   uint64   `json:"local_worker_visit,omitempty"`
	ExecutionRole      string   `json:"execution_role,omitempty"`
	ReportPolicy       string   `json:"report_policy,omitempty"`
	ContextEvidenceIDs []string `json:"context_evidence_ids,omitempty"`
	CompletionCriteria string   `json:"completion_criteria,omitempty"`
	// ModelBinding is the server-owned effective route frozen at first claim.
	ModelBinding       *ModelSelection           `json:"model_binding,omitempty"`
	Stage              bool                      `json:"stage,omitempty"`
	EvidenceScope      *EvidenceScope            `json:"evidence_scope,omitempty"`
	ModelSelection     *ModelSelection           `json:"model_selection,omitempty"`
	RequiredImageInput bool                      `json:"required_image_input,omitempty"`
	HandoffTaskIDs     []string                  `json:"handoff_task_ids,omitempty"`
	ResourceKeys       []string                  `json:"resource_keys,omitempty"`
	RequiredToolIDs    []string                  `json:"required_tool_ids,omitempty"`
	RequiredAssetIDs   []string                  `json:"required_asset_ids,omitempty"`
	ExpectedArtifacts  []string                  `json:"expected_artifacts,omitempty"`
	BlockedReason      *TaskBlockedError         `json:"blocked_reason,omitempty"`
	InputAttachmentIDs []string                  `json:"input_attachment_ids,omitempty"`
	Priority           int                       `json:"priority,omitempty"`
	EstimatedSeconds   int64                     `json:"estimated_seconds,omitempty"`
	ExpectedProgress   string                    `json:"expected_progress,omitempty"`
	Mode               string                    `json:"mode,omitempty"`
	ID                 string                    `json:"id"`
	Goal               string                    `json:"goal"`
	Dependencies       []string                  `json:"dependencies,omitempty"`
	AssetIDs           []string                  `json:"asset_ids,omitempty"`
	SuccessContains    string                    `json:"success_contains,omitempty"`
	Requirements       []VerificationRequirement `json:"requirements,omitempty"`
	Started            bool                      `json:"started,omitempty"`
	DispositionReason  string                    `json:"disposition_reason,omitempty"`
	ReplacementTaskID  string                    `json:"replacement_task_id,omitempty"`
	PreviousStatus     string                    `json:"previous_status,omitempty"`
	Status             string                    `json:"status"`
	WorkerID           string                    `json:"worker_id,omitempty"`
	ChildRunID         string                    `json:"child_run_id,omitempty"`
	LeaseUntil         time.Time                 `json:"lease_until,omitempty"`
	EvidenceIDs        []string                  `json:"evidence_ids,omitempty"`
	EvidenceRunID      string                    `json:"evidence_run_id,omitempty"`
	Error              string                    `json:"error,omitempty"`
}
type PlanState struct {
	ContinuousDispatch []string       `json:"continuous_dispatch,omitempty"`
	WorkProgress       []WorkProgress `json:"work_progress,omitempty"`
	Capacity           int            `json:"capacity"`
	ReasonedThrough    int            `json:"reasoned_through"`
	Tasks              []PlanTask     `json:"tasks"`
	Frontier           []string       `json:"frontier"`
}

var errWorkerCapacity = errors.New("worker capacity reached")

// Capacity and completion share the same lifecycle boundary. A disposition
// retires a settled attempt without rewriting its historical uncertain result.
func workerUnsettled(s *Snapshot, w AgentWorker) bool {
	if w.Status == "running" || w.Status == "starting" || w.Status == "cancelling" || w.CleanupStatus != "completed" {
		return true
	}
	if w.Status != "uncertain" {
		return false
	}
	for _, task := range s.Plan.Tasks {
		if task.ID == w.TaskID && task.WorkerID == w.ID && task.ChildRunID == w.RunID && taskDisposed(task) && strings.TrimSpace(task.DispositionReason) != "" && (w.Visit == 0 || w.SettledVisit != nil && *w.SettledVisit == w.Visit) {
			return false
		}
	}
	return true
}

// Local occupancy also tracks incomplete manual tasks. Tree admission dedupes
// a current executor's one local task in workerCapacityLocked.
func occupiedWorkerSlots(s *Snapshot) int {
	active := 0
	for _, w := range s.Workers {
		if workerUnsettled(s, w) {
			active++
		}
	}
	for _, task := range s.Plan.Tasks {
		if task.Status == "running" || task.Status == "uncertain" {
			counted := false
			for _, w := range s.Workers {
				counted = counted || w.ID == task.WorkerID && w.TaskID == task.ID && w.RunID == task.ChildRunID && workerUnsettled(s, w)
			}
			if !counted {
				active++
			}
		}
	}
	return active
}

func refreshFrontier(p *PlanState) {
	p.Frontier = []string{}
	done := map[string]bool{}
	for _, t := range p.Tasks {
		done[t.ID] = taskDone(t)
	}
	ordered := append([]PlanTask(nil), p.Tasks...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Priority > ordered[j].Priority })
	for _, t := range ordered {
		ready := t.Status == "pending"
		for _, dep := range t.Dependencies {
			ready = ready && done[dep]
		}
		if ready {
			p.Frontier = append(p.Frontier, t.ID)
		}
	}
}

func (a *Agent) SetPlan(id string, tasks []PlanTask) (Snapshot, error) {
	return a.UpdatePlan(id, tasks, "replace")
}

// UpdatePlan applies append/patch atomically using the same frozen-contract checks.
func (a *Agent) UpdatePlan(id string, tasks []PlanTask, mode string) (Snapshot, error) {
	return a.updatePlan(id, tasks, mode, 0, false, nil)
}

// ARTEX e6ec569 server/conversations.go:622 reserves admission under its queue
// lock before launch. Trace publishes the DAG and ceiling under its Store lock.
func (a *Agent) updatePlan(id string, tasks []PlanTask, mode string, capacity int, modelCall bool, taskPatches []map[string]json.RawMessage) (Snapshot, error) {
	return a.store.Update(id, func(s *Snapshot) error {
		if modelCall && s.Run.ParentTaskID == "" && len(tasks) > 0 && len(s.Plan.Tasks) == 0 && s.Plan.Capacity == 0 && capacity == 0 {
			return fmt.Errorf("first task plan requires explicit capacity: use the observed shared resource limit; five is the default ceiling, not a dispatch target")
		}
		if capacity != 0 {
			if err := setPlanCapacity(s, capacity); err != nil {
				return err
			}
		}
		tasks = append([]PlanTask(nil), tasks...)
		if err := validatePlanWorkerCeiling(s, s.Plan.Capacity); err != nil {
			return err
		}
		switch mode {
		case "", "replace":
		case "append", "patch":
			merged := append([]PlanTask(nil), s.Plan.Tasks...)
			seen := map[string]bool{}
			for patchIndex, t := range tasks {
				if seen[t.ID] {
					return fmt.Errorf("duplicate task %s", t.ID)
				}
				seen[t.ID] = true
				found := false
				for i := range merged {
					if merged[i].ID == t.ID {
						if mode == "append" {
							return fmt.Errorf("append task already exists: %s", t.ID)
						}
						if mode == "patch" && taskPatches != nil {
							raw, err := json.Marshal(merged[i])
							if err != nil {
								return err
							}
							var fields map[string]json.RawMessage
							if err := json.Unmarshal(raw, &fields); err != nil {
								return err
							}
							for key, value := range taskPatches[patchIndex] {
								fields[key] = value
							}
							raw, err = json.Marshal(fields)
							if err != nil {
								return err
							}
							var patched PlanTask
							if err := json.Unmarshal(raw, &patched); err != nil {
								return err
							}
							t = patched
						}
						merged[i] = t
						found = true
						break
					}
				}
				if !found {
					merged = append(merged, t)
				}
			}
			tasks = merged
		default:
			return fmt.Errorf("plan mode must be replace, append or patch")
		}
		old := map[string]PlanTask{}
		for _, t := range s.Plan.Tasks {
			old[t.ID] = t
		}
		byID := map[string]PlanTask{}
		for i := range tasks {
			t := tasks[i]
			switch t.ReportPolicy {
			case "", "all", "final", "on_request":
			default:
				return fmt.Errorf("task %s report_policy must be all, final or on_request", t.ID)
			}
			if len(t.ContextEvidenceIDs) > 8 {
				return fmt.Errorf("task context_evidence_ids is limited to eight explicit parent sources")
			}
			if previous, ok := old[t.ID]; !ok || !taskStarted(s, previous) {
				for _, eid := range t.ContextEvidenceIDs {
					if _, ok := verifiedOutput(s, eid); !ok {
						return fmt.Errorf("task context source is not verified parent evidence: %s", eid)
					}
				}
			}
			if err := validateEvidenceScope(t.EvidenceScope); err != nil {
				return err
			}
			if t.Stage && s.RootContract == nil {
				return fmt.Errorf("stage tasks require an explicit root contract")
			}
			if t.EvidenceScope != nil {
				copy := *t.EvidenceScope
				t.EvidenceScope = &copy
			}
			if t.EstimatedSeconds < 0 || t.EstimatedSeconds > maxBudgetSeconds {
				return fmt.Errorf("task %s estimated_seconds must be 0..%d", t.ID, maxBudgetSeconds)
			}
			if err := validateTaskWork(t); err != nil {
				return err
			}
			if previous, exists := old[t.ID]; exists {
				if len(previous.WorkItems) > 0 && valueHash(previous.WorkItems) != valueHash(t.WorkItems) {
					return fmt.Errorf("declared finite work is immutable: %s", t.ID)
				}
				t.Remaining = previous.Remaining
			} else if len(t.Remaining) > 0 {
				return fmt.Errorf("task remaining work is server-owned")
			}
			if err := ValidateRequirements(t.Requirements); err != nil {
				return fmt.Errorf("task %s requirements: %w", t.ID, err)
			}
			inputs, err := taskInputAttachments(s, t.InputAttachmentIDs)
			if err != nil {
				return err
			}
			// Persist the inferred native-image requirement so a replacement cannot
			// silently weaken it by dropping an explicit route for a text default.
			if t.ModelSelection != nil {
				for _, input := range inputs {
					if nativeImageMIME(input.MIMEType) {
						t.RequiredImageInput = true
					}
				}
			}
			if t.ID == rootWorkTaskID {
				return fmt.Errorf("task id %s is reserved for root work references", rootWorkTaskID)
			}
			if t.ID == "" || strings.TrimSpace(t.Goal) == "" {
				return fmt.Errorf("task id and goal required")
			}
			for _, ids := range [][]string{t.ResourceKeys, t.RequiredToolIDs, t.RequiredAssetIDs, t.ExpectedArtifacts, t.HandoffTaskIDs} {
				seen := map[string]bool{}
				for _, value := range ids {
					if strings.TrimSpace(value) == "" || seen[value] {
						return fmt.Errorf("task %s has empty or duplicate scheduling metadata", t.ID)
					}
					seen[value] = true
				}
			}
			if t.Mode != "" && t.Mode != "reason" && t.Mode != "explore" {
				return fmt.Errorf("invalid task mode %s", t.Mode)
			}
			if _, ok := byID[t.ID]; ok {
				return fmt.Errorf("duplicate task %s", t.ID)
			}
			if previous, ok := old[t.ID]; ok && taskStarted(s, previous) {
				if t.LocalExecution && !previous.LocalExecution || t.LocalWorkerVisit != 0 && t.LocalWorkerVisit != previous.LocalWorkerVisit {
					return fmt.Errorf("task %s local execution identity is server-owned", t.ID)
				}
				if t.ModelBinding != nil && (previous.ModelBinding == nil || *t.ModelBinding != *previous.ModelBinding) {
					return fmt.Errorf("task %s model_binding is server-owned", t.ID)
				}
				if strings.Join(previous.AssetIDs, "\x00") != strings.Join(t.AssetIDs, "\x00") {
					return fmt.Errorf("started task assets immutable: %s", t.ID)
				}
				if previous.CompletionCriteria != t.CompletionCriteria || !sameTaskWork(previous, t) || !sameTaskSchedulingContract(previous, t) || !sameStageModelContract(previous, t) {
					return fmt.Errorf("started task scheduling contract immutable: %s", previous.ID)
				}
				if previous.Stage != t.Stage || !sameEvidenceScope(previous.EvidenceScope, t.EvidenceScope) || previous.Goal != t.Goal || strings.Join(previous.Dependencies, "\x00") != strings.Join(t.Dependencies, "\x00") || strings.Join(previous.InputAttachmentIDs, "\x00") != strings.Join(t.InputAttachmentIDs, "\x00") || previous.SuccessContains != t.SuccessContains || !sameTaskRequirements(previous.Requirements, t.Requirements) {
					return fmt.Errorf("started task immutable: %s", previous.ID)
				}
				t = previous
			} else {
				if t.LocalExecution || t.LocalWorkerVisit != 0 {
					return fmt.Errorf("task %s local execution identity is server-owned", t.ID)
				}
				if t.ModelBinding != nil {
					return fmt.Errorf("task %s model_binding is server-owned", t.ID)
				}
				if err := a.preflightStageModel(s, t); err != nil {
					return err
				}
				if t.ModelSelection != nil {
					copy := *t.ModelSelection
					t.ModelSelection = &copy
				}
				t.Status, t.WorkerID, t.ChildRunID = "pending", "", ""
				t.DispatchPhase = ""
				t.BlockedReason = nil
				t.Started = false
				t.DispositionReason, t.ReplacementTaskID, t.PreviousStatus, t.Error = "", "", "", ""
				t.EvidenceIDs, t.EvidenceRunID, t.LeaseUntil = nil, "", time.Time{}
			}
			tasks[i] = t
			byID[t.ID] = t
		}
		if err := validateRootWorkLinks(s, tasks); err != nil {
			return err
		}
		for _, task := range tasks {
			previous := old[task.ID]
			for _, ref := range task.Continues {
				existed := false
				for _, oldRef := range previous.Continues {
					existed = existed || oldRef == ref
				}
				if !existed {
					if err := continuationHold(s.Plan, ref); err != nil {
						return err
					}
				}
			}
		}
		for _, task := range tasks {
			if len(task.HandoffTaskIDs) > 4 {
				return fmt.Errorf("task %s handoff_task_ids is limited to four explicit sources", task.ID)
			}
			for _, source := range task.HandoffTaskIDs {
				if _, ok := byID[source]; !ok || source == task.ID {
					return fmt.Errorf("task %s has invalid handoff source %s", task.ID, source)
				}
			}
		}
		visiting, done := map[string]bool{}, map[string]bool{}
		includeHandoffs := true
		var visit func(string) error
		visit = func(id string) error {
			if visiting[id] {
				return fmt.Errorf("dependency cycle at %s", id)
			}
			if done[id] {
				return nil
			}
			t, ok := byID[id]
			if !ok {
				return fmt.Errorf("unknown dependency %s", id)
			}
			visiting[id] = true
			for _, dep := range t.Dependencies {
				if err := visit(dep); err != nil {
					return err
				}
			}
			for _, source := range t.HandoffTaskIDs {
				if !includeHandoffs {
					continue
				}
				if err := visit(source); err != nil {
					return err
				}
			}
			if t.Status == "superseded" {
				replacement, ok := byID[t.ReplacementTaskID]
				if !ok || !taskContractCovers(replacement, t) {
					return fmt.Errorf("replacement for task %s must preserve its acceptance contract", t.ID)
				}
				if !includeHandoffs {
					if err := visit(t.ReplacementTaskID); err != nil {
						return err
					}
				}
			}
			visiting[id] = false
			done[id] = true
			return nil
		}
		for id := range byID {
			if err := visit(id); err != nil {
				return err
			}
		}
		// Historical handoffs and aggregate replacement links point in opposite
		// directions. Check each graph with dependencies, not their union.
		includeHandoffs = false
		visiting, done = map[string]bool{}, map[string]bool{}
		for id := range byID {
			if err := visit(id); err != nil {
				return err
			}
		}
		for _, t := range s.Plan.Tasks {
			if taskStarted(s, t) || len(t.WorkItems) > 0 || len(t.Remaining) > 0 {
				if _, ok := byID[t.ID]; !ok {
					return fmt.Errorf("cannot remove started task %s", t.ID)
				}
			}
		}
		// Only a task present before and after the edit keeps its selection.
		// This also drops stale selections in old snapshots on a same-ID append.
		s.Plan.ContinuousDispatch = slices.DeleteFunc(s.Plan.ContinuousDispatch, func(id string) bool {
			_, existed := old[id]
			_, kept := byID[id]
			return !existed || !kept
		})
		s.Plan.Tasks = tasks
		if s.Plan.Capacity == 0 && (!modelCall || len(tasks) > 0) {
			s.Plan.Capacity = defaultWorkerCapacity(s)
		}
		// Updating a plan does not acknowledge observations. Only a successful
		// model request's archived PlannerThrough consumes its exact fact batch.
		refreshFrontier(&s.Plan)
		addEvent(s, "plan_updated", "计划与依赖已保存", s.Plan)
		return nil
	})
}

func planTask(s *Snapshot, id string) (*PlanTask, error) {
	for i := range s.Plan.Tasks {
		if s.Plan.Tasks[i].ID == id {
			return &s.Plan.Tasks[i], nil
		}
	}
	return nil, fmt.Errorf("unknown task %s", id)
}

func (a *Agent) ClaimTask(id, taskID, workerID string, leaseSeconds int) (Snapshot, error) {
	return a.claimTask(context.Background(), id, taskID, workerID, leaseSeconds)
}

func (a *Agent) claimTask(ctx context.Context, id, taskID, workerID string, leaseSeconds int) (Snapshot, error) {
	return a.claimTaskWithChild(ctx, id, taskID, workerID, leaseSeconds, "", a.store.Update)
}

func (a *Agent) claimTaskWithChild(ctx context.Context, id, taskID, workerID string, leaseSeconds int, childID string, update func(string, func(*Snapshot) error) (Snapshot, error)) (Snapshot, error) {
	if workerID == "" || leaseSeconds <= 0 {
		return Snapshot{}, fmt.Errorf("worker and positive lease required")
	}
	if int64(leaseSeconds) > maxBudgetSeconds {
		return Snapshot{}, fmt.Errorf("lease_seconds exceeds duration range (%d)", maxBudgetSeconds)
	}
	var blocked *TaskBlockedError
	var unchangedBlocked *Snapshot
	snapshot, err := update(id, func(s *Snapshot) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ctx.Value(continuedDispatchKey{}) == true && !hasString(s.Plan.ContinuousDispatch, taskID) {
			return &schedulingCandidateChangedError{TaskID: taskID}
		}
		if err := a.checkTaskAdmissionLocked(s); err != nil {
			return err
		}
		t, err := planTask(s, taskID)
		if err != nil {
			if childID != "" {
				return &schedulingCandidateChangedError{TaskID: taskID}
			}
			return err
		}
		if childID != "" && t.Status != "pending" && t.Status != "blocked_capability" {
			return &schedulingCandidateChangedError{TaskID: taskID}
		}
		local, err := a.localWorkerClaimLocked(s, taskID, workerID)
		if err != nil {
			return err
		}
		if t.LocalExecution && !local {
			return fmt.Errorf("local task execution identity changed")
		}
		if t.Status != "running" {
			missing, err := a.taskHandoffPrerequisitesLocked(s, *t)
			if err != nil {
				return err
			}
			if len(missing) != 0 {
				return &HandoffNotReadyError{TaskID: taskID, Sources: missing}
			}
		}
		firstClaim := t.Status != "running"
		if firstClaim {
			if err := a.preflightStageModel(s, *t); err != nil {
				return err
			}
		}
		if !firstClaim {
			if t.ChildRunID != "" {
				return fmt.Errorf("delegated lease renewal requires the active child visit, not just worker ID %s", workerID)
			}
			if t.WorkerID != workerID || !local && !t.LeaseUntil.After(time.Now()) {
				return fmt.Errorf("task lease unavailable; recover expired worker explicitly")
			}
		} else {
			if t.Status == "pending" || t.Status == "blocked_capability" {
				blocked, err = a.taskPrerequisitesLocked(s, *t)
				if err != nil {
					return err
				}
				if blocked != nil {
					// Rechecking an unchanged prerequisite is not a state transition.
					// Update already verified sources (and persisted any revocation)
					// before this callback; retain that complete snapshot for callers.
					if t.Status == "blocked_capability" && t.Error == blocked.Error() && valueHash(t.BlockedReason) == valueHash(blocked) {
						unchangedBlocked = s
						return blocked
					}
					if valueHash(t.BlockedReason) != valueHash(blocked) {
						t.Status, t.BlockedReason, t.Error = "blocked_capability", blocked, blocked.Error()
						addEvent(s, "task_blocked_capability", "任务缺少显式必需能力或资产，未创建 Worker", blocked)
					}
					refreshFrontier(&s.Plan)
					return nil
				}
				if t.Status == "blocked_capability" {
					t.Status, t.BlockedReason, t.Error = "pending", nil, ""
					addEvent(s, "task_capability_restored", "任务必需能力已恢复", map[string]string{"task_id": t.ID})
				}
			}
			refreshFrontier(&s.Plan)
			if !hasString(s.Plan.Frontier, taskID) {
				if childID != "" {
					return &schedulingCandidateChangedError{TaskID: taskID}
				}
				return fmt.Errorf("task is not on frontier")
			}
			if !local {
				if err := a.checkWorkerCapacityLocked(s, 1); err != nil {
					return err
				}
			}
			if err := a.checkContinuationsLocked(s, *t); err != nil {
				return err
			}
			if err := a.claimResourcesLocked(ctx, s, *t, local && childID == "", childID != ""); err != nil {
				return err
			}
			if childID != "" && a.beforeDispatchClaim != nil {
				a.beforeDispatchClaim(ctx, id)
			}
			if err := a.checkDispatchWindowLocked(s); err != nil {
				return err
			}
			admission := "worker"
			if local {
				admission = "local"
			}
			if err := a.checkTreeBudgetLocked(s, admission); err != nil {
				return err
			}
			binding, err := a.stageModelSelection(*t)
			if err != nil {
				return err
			}
			if local && !sameWorkerModel(binding, s.Run.ModelSelection) {
				return fmt.Errorf("local task model route differs from its current worker; dispatch after capacity is available")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			t.ModelBinding = binding
			t.LocalExecution, t.LocalWorkerVisit = local, 0
			if local {
				t.LocalWorkerVisit = a.workerVisit
			}
			t.Status = "running"
			t.Started = true
			t.WorkerID = workerID
			if childID != "" {
				t.ChildRunID, t.DispatchPhase = childID, "preparing"
			}
		}
		t.LeaseUntil = time.Now().UTC().Add(time.Duration(leaseSeconds) * time.Second)
		refreshFrontier(&s.Plan)
		if firstClaim {
			addEvent(s, "task_claimed", "任务 lease 已保存", *t)
		}
		return nil
	})
	if err != nil {
		if unchangedBlocked != nil && err == blocked {
			return *unchangedBlocked, err
		}
		return snapshot, err
	}
	if blocked != nil {
		return snapshot, blocked
	}
	return snapshot, nil
}

// Only the active child lifecycle calls this while holding its child Run lock.
// Waiting for a Store transaction must not revoke the same live executor.
// Public ClaimTask remains strict for expired/manual claims.
func (a *Agent) renewActiveWorkerLease(ctx context.Context, id string, w AgentWorker) error {
	_, err := a.store.Update(id, func(s *Snapshot) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := a.checkReportParent(s); err != nil {
			return err
		}
		t, err := planTask(s, w.TaskID)
		if err != nil {
			return err
		}
		if t.Status != "running" && !taskDone(*t) || t.WorkerID != w.ID || t.ChildRunID != w.RunID {
			return fmt.Errorf("worker ownership changed")
		}
		for _, current := range s.Workers {
			if current.ID == w.ID && current.RunID == w.RunID && current.TaskID == w.TaskID && current.Visit == w.Visit && current.Status == "running" {
				if taskDone(*t) {
					child, err := a.store.loadLocked(w.RunID)
					if err != nil || !reportBusinessContinuing(s.Run.ID, current, &child) {
						return fmt.Errorf("report continuation source or visit changed")
					}
				}
				t.LeaseUntil = time.Now().UTC().Add(30 * time.Second)
				return nil
			}
		}
		return fmt.Errorf("active worker identity is missing")
	})
	return err
}

func (a *Agent) CompleteTask(id, taskID, workerID, status string, evidenceIDs []string) (Snapshot, error) {
	return a.store.Update(id, func(s *Snapshot) error {
		t, err := planTask(s, taskID)
		if err != nil {
			return err
		}
		if t.Status != "running" || t.WorkerID != workerID || !t.LocalExecution && !t.LeaseUntil.After(time.Now()) {
			return fmt.Errorf("task lease not held")
		}
		if t.LocalExecution {
			if local, err := a.localWorkerClaimLocked(s, taskID, workerID); err != nil || !local {
				return fmt.Errorf("local task execution identity changed: %v", err)
			}
		}
		if t.ChildRunID != "" {
			return fmt.Errorf("dispatched child tasks are settled by their worker lifecycle")
		}
		if status != "completed" && status != "verified" && status != "failed" {
			return fmt.Errorf("invalid completion status")
		}
		for _, action := range s.Actions {
			if action.PlanTaskID == t.ID && a.registry.unresolvedExecution(action) {
				return &ExecutionIsolationError{Owner: id + "/" + t.ID}
			}
		}
		if status == "verified" {
			if !taskScopeMatches(s, *t) {
				return fmt.Errorf("scoped task requires matching execution context")
			}
			if t.SuccessContains == "" && len(t.Requirements) == 0 {
				return fmt.Errorf("task has no business verification predicate")
			}
			if len(t.Requirements) > 0 && !taskRequirementsSatisfied(s, *t) {
				return fmt.Errorf("task structured requirements have not passed in this run")
			}
			matched := t.SuccessContains == ""
			for _, ev := range evidenceIDs {
				output, ok := verifiedOutput(s, ev)
				if !ok {
					return fmt.Errorf("invalid execution evidence %s", ev)
				}
				matched = matched || strings.Contains(output, t.SuccessContains)
			}
			if !matched {
				return fmt.Errorf("task predicate not satisfied")
			}
		}
		t.Status = status
		t.EvidenceIDs = evidenceIDs
		t.EvidenceRunID = id
		t.LeaseUntil = time.Time{}
		refreshFrontier(&s.Plan)
		addEvent(s, "task_completed", "任务结果已保存", *t)
		return nil
	})
}

func (a *Agent) SetPlanCapacity(id string, capacity int) (Snapshot, error) {
	return a.store.Update(id, func(s *Snapshot) error { return setPlanCapacity(s, capacity) })
}

func setPlanCapacity(s *Snapshot, capacity int) error {
	if capacity < 1 || capacity > 32 {
		return fmt.Errorf("capacity must be 1..32")
	}
	if s.Run.ParentTaskID != "" {
		return fmt.Errorf("worker capacity belongs to the root conversation")
	}
	if err := validatePlanWorkerCeiling(s, capacity); err != nil {
		return err
	}
	s.Plan.Capacity = capacity
	addEvent(s, "worker_capacity_updated", "根会话整树 Worker 并发容量已更新", map[string]int{"capacity": capacity})
	return nil
}

// DispatchFrontier preserves the worker-list API, including the nested capacity
// error. Consumers that need to distinguish waits from an empty frontier use
// DispatchFrontierResult; neither entry point repeats a dispatch for diagnosis.
func (a *Agent) DispatchFrontier(ctx context.Context, id string) ([]AgentWorker, error) {
	result, err := a.DispatchFrontierResult(ctx, id)
	if err == nil && result.nestedCapacity != nil {
		err = result.nestedCapacity
	}
	return result.Workers, err
}

func (a *Agent) DispatchFrontierResult(ctx context.Context, id string) (FrontierDispatchResult, error) {
	return a.dispatchFrontierResult(ctx, ctx, id)
}

func (a *Agent) dispatchFrontierResult(ctx, lifetime context.Context, id string) (FrontierDispatchResult, error) {
	return a.dispatchSelectedFrontier(ctx, lifetime, id, false)
}

func (a *Agent) dispatchSelectedFrontier(ctx, lifetime context.Context, id string, continued bool) (FrontierDispatchResult, error) {
	if err := errors.Join(ctx.Err(), lifetime.Err()); err != nil {
		return FrontierDispatchResult{}, err
	}
	s, err := a.store.Load(id)
	if err != nil {
		return FrontierDispatchResult{}, err
	}
	return a.dispatchObservedFrontier(ctx, ctx, lifetime, Observation{Run: s.Run, Plan: s.Plan, Workers: s.Workers}, continued)
}

// An observation proposes candidates only. Claim and registration each recheck
// selection, ownership and tree capacity under their own Store transaction.
func (a *Agent) dispatchObservedFrontier(claim, ctx, lifetime context.Context, s Observation, continued bool) (FrontierDispatchResult, error) {
	result := FrontierDispatchResult{Workers: []AgentWorker{}, State: "no_ready_tasks"}
	if runningChildCount(s.Workers) > 0 {
		result.State = "waiting_for_worker"
	}
	frontier := append([]string(nil), s.Plan.Frontier...)
	availableSlots := -1
	if s.Run.ParentTaskID == "" {
		capacity, err := workerCapacityState(&Snapshot{Run: s.Run, Plan: s.Plan})
		if err != nil {
			return result, err
		}
		availableSlots = capacity.Capacity - occupiedWorkerSlots(&Snapshot{Run: s.Run, Plan: s.Plan, Workers: s.Workers})
	}
	if continued {
		claim = context.WithValue(claim, continuedDispatchKey{}, true)
		ctx = context.WithValue(ctx, continuedDispatchKey{}, true)
		frontier = filterContinuedFrontier(s.Plan, frontier)
	}
	done := make(map[string]bool, len(s.Plan.Tasks))
	for _, task := range s.Plan.Tasks {
		done[task.ID] = taskDone(task)
	}
	for _, task := range s.Plan.Tasks {
		if continued && !hasString(s.Plan.ContinuousDispatch, task.ID) {
			continue
		}
		if task.Status != "pending" && task.Status != "blocked_capability" {
			continue
		}
		var missing []string
		for _, dep := range task.Dependencies {
			if !done[dep] {
				missing = append(missing, dep)
			}
		}
		if len(missing) > 0 {
			result.Blockers = append(result.Blockers, DispatchBlocker{task.ID, "dependency", "dependency_or_plan_change", strings.Join(missing, ", ")})
		} else if task.Status == "blocked_capability" && (!continued || hasString(s.Plan.ContinuousDispatch, task.ID)) {
			frontier = append(frontier, task.ID)
		}
	}
	// Restored capability candidates compete at their declared priority, not
	// after every pending task merely because their prerequisite was missing.
	priorities := map[string]int{}
	for _, task := range s.Plan.Tasks {
		priorities[task.ID] = task.Priority
	}
	sort.SliceStable(frontier, func(i, j int) bool { return priorities[frontier[i]] > priorities[frontier[j]] })
	for i, taskID := range frontier {
		if continued && s.Run.ParentTaskID == "" && availableSlots <= 0 {
			for _, deferred := range frontier[i:] {
				result.Blockers = append(result.Blockers, DispatchBlocker{deferred, "deferred_capacity", "tree_capacity_change", "saved root occupancy already fills the root capacity"})
			}
			break
		}
		w, err := a.dispatchTaskWithClaim(claim, ctx, lifetime, s.Run.ID, taskID)
		if err == nil {
			result.Workers = append(result.Workers, w)
			result.State = "dispatched"
			if availableSlots > 0 {
				availableSlots--
			}
			continue
		}
		start := len(result.Blockers)
		if !collectDispatchBlockers(err, taskID, &result.Blockers) {
			result.Blockers = result.Blockers[:start]
			result.State = "error"
			return result, err
		}
		var capacity *WorkerCapacityError
		if errors.As(err, &capacity) {
			if len(result.Workers) == 0 && s.Run.ParentTaskID != "" {
				result.nestedCapacity = capacity
			}
			for _, deferred := range frontier[i+1:] {
				result.Blockers = append(result.Blockers, DispatchBlocker{deferred, "deferred_capacity", "tree_capacity_change", "not inspected after capacity was reached"})
			}
			break
		}
	}
	if result.State == "no_ready_tasks" {
		if len(result.Blockers) == 0 {
			// There may be no candidate after its last attempt was retired.
			// An empty frontier is not a receipt for a remaining obligation.
			for _, work := range s.Plan.WorkProgress {
				if continued && !hasString(s.Plan.ContinuousDispatch, work.TaskID) {
					continue
				}
				if work.Status != "verified" {
					result.Blockers = append(result.Blockers, DispatchBlocker{work.TaskID, "unverified_work", "evidence_or_plan_change", work.ItemID + ": " + work.Status})
				}
			}
		}
		if len(result.Blockers) > 0 {
			result.State = "blocked"
		}
	}
	return result, nil
}
