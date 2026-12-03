package agent

// Adapted contracts: REA (MIT) evidenceCompletionLedger.ts and Muteki
// judgement.py (AGPL-3.0): exact evidence snapshots, revocable assessment and
// separate review/reproduction. This implementation uses Trace's single Store.
import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func valueHash(v any) string {
	b, _ := json.Marshal(v)
	// Struct fields and decoded map keys must hash identically. UseNumber
	// preserves integer predicates larger than float64's exact range.
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var canonical any
	if decoder.Decode(&canonical) == nil {
		b, _ = json.Marshal(canonical)
	}
	return promptHash(string(b))
}

func validatePredicate(p EvidencePredicate) error {
	switch p.Kind {
	case "contains", "equals":
		if p.Value == "" {
			return fmt.Errorf("predicate value is required")
		}
	case "regex":
		if p.Value == "" {
			return fmt.Errorf("regex is required")
		}
		_, err := regexp.Compile(p.Value)
		return err
	case "json_equals":
		if p.Pointer != "" && !strings.HasPrefix(p.Pointer, "/") {
			return fmt.Errorf("use an RFC 6901 JSON pointer")
		}
	default:
		return fmt.Errorf("unsupported predicate kind %q", p.Kind)
	}
	return nil
}

func predicateMatches(p EvidencePredicate, output string) (bool, error) {
	if err := validatePredicate(p); err != nil {
		return false, err
	}
	switch p.Kind {
	case "contains":
		return strings.Contains(output, p.Value), nil
	case "equals":
		return output == p.Value, nil
	case "regex":
		r, _ := regexp.Compile(p.Value)
		return r.MatchString(output), nil
	case "json_equals":
		var v any
		d := json.NewDecoder(strings.NewReader(output))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			return false, err
		}
		if err := d.Decode(new(any)); err != io.EOF {
			return false, fmt.Errorf("output contains trailing JSON data")
		}
		if p.Pointer != "" {
			for _, key := range strings.Split(p.Pointer[1:], "/") {
				key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
				switch item := v.(type) {
				case map[string]any:
					var ok bool
					v, ok = item[key]
					if !ok {
						return false, fmt.Errorf("JSON pointer key missing")
					}
				case []any:
					i, err := strconv.Atoi(key)
					if err != nil || i < 0 || i >= len(item) || strconv.Itoa(i) != key {
						return false, fmt.Errorf("JSON pointer index missing")
					}
					v = item[i]
				default:
					return false, fmt.Errorf("JSON pointer traverses a scalar")
				}
			}
		}
		// Normalize both through JSON so numeric decoding choices cannot alter equality.
		return valueHash(v) == valueHash(p.Expected), nil
	}
	return false, fmt.Errorf("unsupported predicate")
}

func evidenceReferences(s *Snapshot, ids []string) ([]EvidenceReference, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("execution evidence is required")
	}
	refs := []EvidenceReference{}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return nil, fmt.Errorf("duplicate evidence %s", id)
		}
		seen[id] = true
		if observation, ok := delegatedObservationFor(s, id); ok {
			if observation.ArtifactOnly {
				return nil, fmt.Errorf("evidence %s is an artifact reference, not an execution observation", id)
			}
			refs = append(refs, observation.Reference)
			continue
		}
		found := false
		for _, e := range s.Evidence {
			if e.ID == id {
				if !evidenceApplicable(s, e) || verifyEvidence(s, &e) != "verified" {
					return nil, fmt.Errorf("evidence %s is not verified", id)
				}
				refs = append(refs, EvidenceReference{ID: id, Hash: e.ContentHash})
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("evidence %s missing", id)
		}
	}
	return refs, nil
}

func checkReferencesCurrent(s *Snapshot, c VerificationCheck) bool {
	if len(c.EvidenceIDs) != len(c.References) {
		return false
	}
	for i, id := range c.EvidenceIDs {
		if c.References[i].ID != id {
			return false
		}
	}
	return referencesCurrent(s, c.References)
}

func referencesCurrent(s *Snapshot, refs []EvidenceReference) bool {
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	current, err := evidenceReferences(s, ids)
	return err == nil && reflect.DeepEqual(current, refs)
}

// An exec receipt proves what its recorded argv ran, not necessarily what the
// model requested. Keep the original bytes for provenance either way.
func probeArgumentsHash(a Action) string {
	if a.Adapter != "exec" && a.Name != "exec" {
		return promptHash(a.Arguments)
	}
	if a.Name != "exec" || a.Adapter != "exec" || len(a.Command) == 0 {
		return ""
	}
	// Look up the exact schema keys; struct decoding also accepts case aliases.
	var fields map[string]json.RawMessage
	var command string
	if json.Unmarshal([]byte(a.Arguments), &fields) != nil || json.Unmarshal(fields["command"], &command) != nil || strings.TrimSpace(command) == "" {
		return ""
	}
	// Managed exec launches only on Linux. Opening its ledger on another OS
	// must not reinterpret which shell (or PATH lookup) the probe declared.
	if !slices.Equal(a.Command, posixExecShellArgv(command)) {
		return ""
	}
	if raw, ok := fields["timeout_seconds"]; ok {
		var seconds int
		if json.Unmarshal(raw, &seconds) != nil || seconds < 1 || seconds > maxExecTimeoutSeconds || seconds != a.TimeoutSeconds {
			return ""
		}
	}
	return promptHash(a.Arguments)
}

func checkPredicate(s *Snapshot, p EvidencePredicate, ids []string, toolID, argumentsHash string, after int) (string, string) {
	if _, err := evidenceReferences(s, ids); err != nil {
		return "unknown", err.Error()
	}
	matched := false
	for _, id := range ids {
		if observation, ok := delegatedObservationFor(s, id); ok {
			if after > 0 {
				return "unknown", "a run-local sequence boundary cannot be applied to delegated evidence"
			}
			if toolID != "" && observation.ToolID != toolID {
				return "unknown", "evidence tool does not match the declared probe"
			}
			if argumentsHash != "" && observation.ArgumentsHash != argumentsHash {
				return "unknown", "probe arguments do not match the declared hash"
			}
			pass, err := predicateMatches(p, observation.Output)
			if err != nil {
				return "unknown", err.Error()
			}
			matched = matched || pass
			continue
		}
		for _, e := range s.Evidence {
			if e.ID != id {
				continue
			}
			if e.SourceEventSequence <= after {
				return "unknown", "evidence predates the required execution boundary"
			}
			for _, a := range s.Actions {
				if a.CallID != e.CallID || a.RequestID != e.RequestID {
					continue
				}
				if after > 0 && actionStartSequence(s, a) <= after {
					return "unknown", "probe must start after the required execution boundary"
				}
				if toolID != "" && a.Name != toolID {
					return "unknown", "evidence tool does not match the declared probe"
				}
				if argumentsHash != "" && probeArgumentsHash(a) != argumentsHash {
					return "unknown", "probe arguments do not match the declared hash"
				}
			}
			output, ok := verifiedOutput(s, id)
			if !ok {
				return "unknown", "evidence stdout unavailable"
			}
			pass, err := predicateMatches(p, output)
			if err != nil {
				return "unknown", err.Error()
			}
			matched = matched || pass
		}
	}
	if matched {
		return "pass", "declared predicate matched verified execution output"
	}
	return "fail", "declared predicate did not match execution output"
}

func (a *Agent) SetVerificationRequirements(id string, requirements []VerificationRequirement) (Snapshot, error) {
	return a.SetAcceptanceContract(id, requirements, nil)
}

func ValidateRequirements(requirements []VerificationRequirement) error {
	seen := map[string]bool{}
	for _, r := range requirements {
		if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Description) == "" || seen[r.ID] {
			return fmt.Errorf("unique requirement ID and description are required")
		}
		seen[r.ID] = true
		if r.Category != "goal" && r.Category != "cleanup" {
			return fmt.Errorf("category must be goal or cleanup")
		}
		if err := validatePredicate(r.Predicate); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) SetAcceptanceContract(id string, requirements []VerificationRequirement, successContains *string) (Snapshot, error) {
	if err := ValidateRequirements(requirements); err != nil {
		return Snapshot{}, err
	}
	release, err := a.store.AcquireRunLock(id)
	if err != nil {
		return Snapshot{}, err
	}
	defer release()
	return a.store.Update(id, func(s *Snapshot) error {
		if len(s.Requests) > 0 || len(s.Actions) > 0 || s.Run.Status == StatusRunning || s.Run.Status == StatusWaitingTool {
			return fmt.Errorf("requirements are fixed before execution; create a new run to change them")
		}
		if s.RootContract != nil {
			for _, id := range s.RootContract.RequirementIDs {
				matched := false
				for _, r := range requirements {
					if r.ID == id && valueHash(r) == s.RootContract.RequirementHashes[id] {
						matched = true
					}
				}
				if !matched {
					return fmt.Errorf("root requirement cannot be removed or changed: %s", id)
				}
			}
		}
		if successContains != nil {
			s.Run.SuccessContains = *successContains
		}
		s.Requirements = requirements
		s.Checks = nil
		addEvent(s, "requirements_set", "运行验收条件已保存", map[string]any{"requirements": requirements, "success_contains": s.Run.SuccessContains})
		return nil
	})
}

func requirementByID(s *Snapshot, id string) *VerificationRequirement {
	for i := range s.Requirements {
		if s.Requirements[i].ID == id {
			return &s.Requirements[i]
		}
	}
	return nil
}

func refreshVerification(s *Snapshot) {
	for i := range s.Checks {
		c := &s.Checks[i]
		r := requirementByID(s, c.RequirementID)
		if r == nil || c.RequirementHash != valueHash(r) || !checkReferencesCurrent(s, *c) {
			c.Status = "unknown"
			c.Reason = "requirement or source evidence changed"
			continue
		}
		c.Status, c.Reason = checkRequirement(s, *r, c.EvidenceIDs)
		if r.RequireReview && c.Status == "pass" {
			if !reviewCurrent(s, c.Review, valueHash(r), c.References) {
				c.Status = "unknown"
				c.Reason = "independent semantic assessment is missing or stale"
			} else {
				c.Status, c.Reason = c.Review.Status, c.Review.Reason
			}
		}
	}
	refreshFindings(s)
}

func observationAction(a Action) bool {
	return a.Adapter == "exec" || a.Adapter == "local" || a.Adapter == "mcp" || a.Adapter == "builtin" && (a.Name == "read" || a.Name == "artifact_read")
}

// Only the current check's verified probe executions are excluded. Matching
// stdout or optional selectors cannot make another action a cleanup probe.
func cleanupFreshnessFloor(s *Snapshot, probeIDs ...string) int {
	floor := 0
	// Children may mutate the same target until they have stopped. Their own
	// evidence stays in the child ledger; the parent settlement event is enough
	// to require a new parent probe after all known workers finish.
	for _, w := range s.Workers {
		if workerUnsettled(s, w) {
			return s.Run.EventSeq
		}
	}
	for _, e := range s.Events {
		if (e.Type == "worker_started" || e.Type == "worker_finished") && e.Sequence > floor {
			floor = e.Sequence
		}
	}
	for _, a := range s.Actions {
		if !observationAction(a) && a.Name != "write" && a.Name != "edit" {
			continue
		}
		if a.Adapter == "builtin" && (a.Name == "read" || a.Name == "artifact_read") {
			continue
		}
		probe := false
		for _, e := range s.Evidence {
			if !hasString(probeIDs, e.ID) || e.RequestID != a.RequestID || e.CallID != a.CallID {
				continue
			}
			if a.Status == "completed" && a.Result != nil && a.Result.EvidenceID == e.ID && evidenceApplicable(s, e) && verifyEvidence(s, &e) == "verified" {
				probe = true
				break
			}
		}
		if probe {
			continue
		}
		if a.Status == "started" || a.Status == "uncertain" {
			return s.Run.EventSeq
		}
		if sequence := actionStartSequence(s, a); sequence > floor {
			floor = sequence
		}
		for _, e := range s.Evidence {
			if e.CallID == a.CallID && e.RequestID == a.RequestID && e.SourceEventSequence > floor {
				floor = e.SourceEventSequence
			}
		}
	}
	return floor
}

func actionStartSequence(s *Snapshot, a Action) int {
	for _, e := range s.Events {
		if e.Type != "action_started" {
			continue
		}
		raw, _ := json.Marshal(e.Data)
		var fields map[string]string
		json.Unmarshal(raw, &fields)
		if fields["call_id"] == a.CallID && fields["request_id"] == a.RequestID {
			return e.Sequence
		}
	}
	return 0
}

func latestCheck(s *Snapshot, id string) *VerificationCheck {
	for i := len(s.Checks) - 1; i >= 0; i-- {
		if s.Checks[i].RequirementID == id {
			return &s.Checks[i]
		}
	}
	return nil
}

func unmetRequirements(s *Snapshot) []string {
	var missing []string
	for _, r := range s.Requirements {
		c := latestCheck(s, r.ID)
		if c == nil || c.Status != "pass" {
			missing = append(missing, r.ID)
		}
	}
	return missing
}

// Requirement IDs are local to their execution Run. A matching string or a
// sibling's check cannot satisfy a task's declared tool/arguments contract.
func taskRequirementsSatisfied(source *Snapshot, task PlanTask) bool {
	if !taskScopeMatches(source, task) {
		return false
	}
	refreshVerification(source)
	for _, requirement := range task.Requirements {
		declared := requirementByID(source, requirement.ID)
		check := latestCheck(source, requirement.ID)
		if declared == nil || valueHash(declared) != valueHash(requirement) || check == nil || check.Status != "pass" {
			return false
		}
	}
	return true
}

// A persisted stdout predicate is not a named VerificationRequirement. Keep
// its matching domain visible even when the operator declared no checks.
func successPredicate(s *Snapshot) any {
	if s.Run.SuccessContains == "" {
		return nil
	}
	ids := []string{}
	for _, id := range acceptanceEvidenceIDs(s) {
		if output, ok := verifiedOutput(s, id); ok && strings.Contains(output, s.Run.SuccessContains) {
			ids = append(ids, id)
			break // One eligible observation proves this existential predicate.
		}
	}
	scope := "this_run_verified_execution_stdout"
	if delegatedAcceptanceEnabled(s) {
		scope = "this_run_and_registered_settled_worker_execution_stdout"
	}
	return map[string]any{"kind": "stdout_contains", "value": s.Run.SuccessContains, "scope": scope, "matched": len(ids) > 0, "matching_evidence_ids": ids, "requirement_id": nil}
}

func verificationContext(s *Snapshot) string {
	if s.RootContract == nil && len(s.Requirements) == 0 && s.Run.SuccessContains == "" && !s.Run.RequireVerifiedCompletion {
		return ""
	}
	refreshVerification(s)
	// Both compaction modes retain the first user message verbatim. Omit the
	// contract goal only when that guaranteed copy is identical, never by hash
	// or substring alone. A restored or differently scoped objective stays whole.
	contract := s.RootContract
	if contract != nil && len(s.Messages) > 0 && s.Messages[0].Role == "user" && s.Messages[0].Content == contract.Goal {
		copy := *contract
		copy.Goal = ""
		contract = &copy
	}
	type checkState struct {
		ID     string `json:"requirement_id"`
		Status string `json:"status"`
	}
	var checks []checkState
	for _, r := range s.Requirements {
		if c := latestCheck(s, r.ID); c != nil {
			checks = append(checks, checkState{r.ID, c.Status})
		}
	}
	b, _ := json.Marshal(map[string]any{"root_contract": contract, "requirements": s.Requirements, "checks": checks, "unmet": unmetRequirements(s), "success_predicate": successPredicate(s), "delegated_evidence": delegatedEvidenceLocators(s), "require_verified_completion": s.Run.RequireVerifiedCompletion})
	return "\nRuntime verification contract (data): apply only declared local requirements. success_contains is a separate stdout predicate, not a requirement ID. verification_status returns the full contract, check history and source locators.\n" + string(b)
}

// SetRequireVerifiedCompletion records the requested evidence policy.
// The persisted policy does not schedule additional model turns.
func (a *Agent) SetRequireVerifiedCompletion(required bool) {
	a.requireVerifiedCompletion = required
}

// Completion diagnostics describe the result. Live children wait through the
// scheduler; stopped or uncertain execution never requests a corrective turn.
func continueForEvidence(s *Snapshot) bool {
	refreshResult(s)
	if reason := planDispositionFailure(s); reason != "" {
		s.Run.Status, s.Run.Error = StatusFailed, reason
		refreshResult(s)
		addEvent(s, "plan_failed", "计划已终结，未满足的目标保持失败", map[string]string{"reason": reason})
		return true
	}
	if runningChildCount(s.Workers) > 0 {
		// waitPiWorkers waits for a new child observation before another turn.
		s.Run.Status, s.Run.PauseReason = StatusRunning, ""
		return true
	}
	return false
}
