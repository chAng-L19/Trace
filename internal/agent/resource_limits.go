package agent

import (
	"fmt"
	"strings"
)

// ResourceLimits records declared or source-bound ceilings, never inferred goal text.
// Worker ceilings govern executor slots, not external instances or API calls.
type ResourceLimits struct {
	WorkerCeiling *WorkerCeiling `json:"worker_ceiling,omitempty"`
}

type WorkerCeiling struct {
	Capacity int    `json:"capacity"`
	Source   string `json:"source"`
	Scope    string `json:"scope"`
}

type WorkerCeilingConflictError struct {
	Capacity int
	Ceiling  WorkerCeiling
}

func (e *WorkerCeilingConflictError) Error() string {
	return fmt.Sprintf("worker capacity %d exceeds declared ceiling %d (source=%q scope=%q); reduce plan capacity before dispatch", e.Capacity, e.Ceiling.Capacity, e.Ceiling.Source, e.Ceiling.Scope)
}

func ValidateResourceLimits(limits *ResourceLimits) error {
	if limits == nil || limits.WorkerCeiling == nil {
		return nil
	}
	ceiling := limits.WorkerCeiling
	if ceiling.Capacity < 1 || ceiling.Capacity > 32 {
		return fmt.Errorf("worker ceiling capacity must be 1..32")
	}
	if strings.TrimSpace(ceiling.Source) == "" {
		return fmt.Errorf("worker ceiling source is required")
	}
	if ceiling.Scope != "root-tree" {
		return fmt.Errorf("worker ceiling scope must be root-tree")
	}
	return nil
}

func defaultWorkerCapacity(s *Snapshot) int {
	capacity := 5
	if s.Run.ParentTaskID == "" && s.Run.ResourceLimits != nil && s.Run.ResourceLimits.WorkerCeiling != nil {
		capacity = min(capacity, s.Run.ResourceLimits.WorkerCeiling.Capacity)
	}
	return capacity
}

func validatePlanWorkerCeiling(s *Snapshot, capacity int) error {
	if s.Run.ParentTaskID != "" {
		return nil
	}
	if err := ValidateResourceLimits(s.Run.ResourceLimits); err != nil {
		return err
	}
	if s.Run.ResourceLimits != nil && s.Run.ResourceLimits.WorkerCeiling != nil && capacity > s.Run.ResourceLimits.WorkerCeiling.Capacity {
		return &WorkerCeilingConflictError{Capacity: capacity, Ceiling: *s.Run.ResourceLimits.WorkerCeiling}
	}
	return nil
}

// ObserveWorkerCeiling pins an explicitly identified numeric observation as a
// tighter root-tree ceiling. An ordinary plan capacity edit is not evidence.
func (a *Agent) ObserveWorkerCeiling(id string, capacity int, evidenceID, pointer string) (Snapshot, error) {
	return a.store.Update(id, func(s *Snapshot) error {
		if s.Run.ParentTaskID != "" {
			return fmt.Errorf("worker ceiling belongs to the root conversation")
		}
		if workerParentStopped(s.Run) {
			return fmt.Errorf("cannot change the ceiling of a stopped run")
		}
		refs, err := evidenceReferences(s, []string{evidenceID})
		if err != nil {
			return err
		}
		output, ok := verifiedOutput(s, evidenceID)
		if !ok {
			return fmt.Errorf("worker ceiling observation %s has no verified output", evidenceID)
		}
		match, err := predicateMatches(EvidencePredicate{Kind: "json_equals", Pointer: pointer, Expected: capacity}, output)
		if err != nil {
			return fmt.Errorf("worker ceiling observation: %w", err)
		}
		if !match {
			return fmt.Errorf("worker ceiling %d does not match observation %s", capacity, evidenceID)
		}
		ceiling := &WorkerCeiling{Capacity: capacity, Scope: "root-tree", Source: "evidence:" + evidenceID + "#" + refs[0].Hash}
		limits := ResourceLimits{}
		if s.Run.ResourceLimits != nil {
			limits = *s.Run.ResourceLimits
		}
		previous := limits.WorkerCeiling
		limits.WorkerCeiling = ceiling
		if err := ValidateResourceLimits(&limits); err != nil {
			return err
		}
		if previous != nil {
			if capacity > previous.Capacity {
				return &WorkerCeilingConflictError{Capacity: capacity, Ceiling: *previous}
			}
			if capacity == previous.Capacity && s.Plan.Capacity <= capacity {
				return nil
			}
			if capacity == previous.Capacity {
				limits.WorkerCeiling = previous
			}
		}
		s.Run.ResourceLimits = &limits
		// Zero means no initial plan capacity was selected. An observation is
		// a ceiling, not permission to select the first plan's concurrency.
		if s.Plan.Capacity > capacity {
			if err := setPlanCapacity(s, capacity); err != nil {
				return err
			}
		}
		addEvent(s, "worker_ceiling_observed", "已按原始观察收紧整树 Worker 上限", map[string]any{"previous": previous, "ceiling": limits.WorkerCeiling, "reference": refs[0], "pointer": pointer})
		return nil
	})
}
