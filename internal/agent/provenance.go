package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unsafe"
)

// Only ordinary Store loads commit revocations. Report reads apply exactly the
// same verification to detached snapshots, including all recursive sources.
type sourceReadMode bool

const (
	readSourceOnly      sourceReadMode = false
	commitSourceChanges sourceReadMode = true
)

func (store *Store) loadVerifiedLocked(id string, visiting map[string]bool) (Snapshot, error) {
	return store.verifySourceLocked(id, visiting, commitSourceChanges)
}

func (store *Store) verifySourceLocked(id string, visiting map[string]bool, mode sourceReadMode) (Snapshot, error) {
	started := time.Now()
	defer store.diagnostics.record(storeSourceVerify, started, 0)
	if visiting[id] {
		return Snapshot{}, fmt.Errorf("cyclic evidence provenance")
	}
	visiting[id] = true
	defer delete(visiting, id)
	snap, err := store.loadRawLocked(id)
	if err != nil {
		return Snapshot{}, err
	}
	return store.verifyLoadedSourceLocked(snap, visiting, mode)
}

// The caller owns the Store fence and has marked the current source as visiting.
func (store *Store) verifyLoadedSourceLocked(snap Snapshot, visiting map[string]bool, mode sourceReadMode) (Snapshot, error) {
	if store.verifyDerivedLocked(&snap, visiting, mode) && mode == commitSourceChanges {
		snap.Run.UpdatedAt = time.Now().UTC()
		if err := store.archiveReportVersions(&snap, false); err != nil {
			return Snapshot{}, err
		}
		if err := store.savePreparedLocked(snap); err != nil {
			return Snapshot{}, err
		}
	}
	return snap, nil
}

func evidenceSupports(source *Snapshot, ids []string, predicate string) bool {
	if source == nil || len(ids) == 0 {
		return false
	}
	matched := predicate == ""
	for _, id := range ids {
		output, valid := verifiedOutput(source, id)
		if !valid {
			return false
		}
		matched = matched || strings.Contains(output, predicate)
	}
	return matched
}

func taskDone(t PlanTask) bool {
	return t.Status == "verified" || t.Status == "completed"
}

func (store *Store) refreshDerivedLocked(s *Snapshot, visiting map[string]bool) bool {
	return store.verifyDerivedLocked(s, visiting, commitSourceChanges)
}

func (store *Store) verifyDerivedLocked(s *Snapshot, visiting map[string]bool, mode sourceReadMode) bool {
	prepared := s.sourcePrefetch
	s.sourcePrefetch = nil
	s.delegatedAcceptance = nil
	previousFrontier := s.Plan.Frontier
	previousWork := valueHash(s.Plan.WorkProgress)
	previousVerification := valueHash(struct {
		Checks   []VerificationCheck
		Findings []Finding
	}{s.Checks, s.Findings})
	changed := false
	sources := map[string]*Snapshot{s.Run.ID: s}
	lastChild := ""
	retainedBytes := int64(0)
	type retainedSource struct {
		id     string
		weight int64
	}
	var retained []retainedSource
	sourceFor := func(runID string) *Snapshot {
		if runID == "" {
			return s
		}
		if source, ok := sources[runID]; ok {
			return source
		}
		sources[runID] = nil
		for _, w := range s.Workers {
			if w.RunID != runID {
				continue
			}
			if lastChild != "" {
				delete(sources, lastChild)
				lastChild = ""
			}
			source, err := store.verifyPreparedProvenanceSourceLocked(runID, visiting, mode, prepared)
			if err == nil && source.Run.ParentRunID == s.Run.ID && source.Run.ParentTaskID == w.TaskID {
				// Repeated passes visit children in similar order. Evict only the
				// tail needed to fit the next child, keeping the prefix reusable.
				weight := store.provenanceSourceBytes(&source)
				for len(retained) > 0 && retainedBytes+weight > largeSnapshotBytes {
					last := retained[len(retained)-1]
					retained = retained[:len(retained)-1]
					delete(sources, last.id)
					retainedBytes -= last.weight
				}
				prepared.releaseUntil(largeSnapshotBytes - retainedBytes - weight)
				if weight <= largeSnapshotBytes {
					retained = append(retained, retainedSource{runID, weight})
					retainedBytes += weight
				} else {
					// Oversized sources still occupy the one-child window alone.
					lastChild = runID
				}
				sources[runID] = &source
			}
			break
		}
		return sources[runID]
	}
	invalidate := func(kind, id, runID, reason string) {
		changed = true
		addEvent(s, "verification_invalidated", "原始证据失效，已撤销派生验证", map[string]string{"kind": kind, "id": id, "source_run_id": runID, "reason": reason})
	}
	for i := range s.Plan.Tasks {
		task := &s.Plan.Tasks[i]
		if task.Status != "verified" && task.Status != "completed" {
			continue
		}
		valid := true
		if task.Status == "verified" {
			source := sourceFor(task.EvidenceRunID)
			valid = taskScopeMatches(source, *task) && (task.SuccessContains != "" || len(task.Requirements) > 0) && evidenceSupports(source, task.EvidenceIDs, task.SuccessContains) && taskRequirementsSatisfied(source, *task)
			if task.EvidenceRunID != "" && task.EvidenceRunID != s.Run.ID {
				valid = valid && taskScopeMatches(source, *task) && task.EvidenceRunID == task.ChildRunID && source != nil && source.Result.Status == "success" && sameTaskRequirements(source.Requirements, task.Requirements)
			}
			if !valid {
				task.Status = "completed"
				task.Error = "source business evidence no longer supports verification"
				invalidate("task", task.ID, task.EvidenceRunID, task.Error)
			}
		}
		if task.ChildRunID != "" {
			source := sourceFor(task.ChildRunID)
			valid = taskScopeMatches(source, *task) && source != nil && !source.Run.Deleted
			failed := valid && (source.Run.Status == StatusFailed || source.Result.Status == "failed")
			valid = valid && (failed || source.Run.Status == StatusCompleted || reportBusinessReady(source))
			if valid {
				valid = false
				for _, w := range s.Workers {
					if w.ID == task.WorkerID && w.TaskID == task.ID && w.RunID == task.ChildRunID && (failed || w.Status == "completed" && w.CleanupStatus == "completed" || reportBusinessSettled(s.Run.ID, w, source) || reportBusinessContinuing(s.Run.ID, w, source)) {
						valid = true
						break
					}
				}
			}
			if valid && failed {
				task.Status, task.Error = "failed", source.Result.TerminalReason
				invalidate("task", task.ID, task.ChildRunID, task.Error)
				continue
			}
		} else {
			valid = true
		}
		if !valid {
			task.Status = "uncertain"
			task.Error = "source execution evidence or child completion is no longer valid"
			invalidate("task", task.ID, task.EvidenceRunID, task.Error)
		}
	}
	// Revoke descendants to a fixed point regardless of task array order. A
	// running child's heartbeat sees uncertain and cancels, without replay.
	for again := true; again; {
		again = false
		done := map[string]bool{}
		for _, t := range s.Plan.Tasks {
			done[t.ID] = taskDone(t)
		}
		for i := range s.Plan.Tasks {
			task := &s.Plan.Tasks[i]
			if task.Status != "running" && !taskDone(*task) {
				continue
			}
			for _, dep := range task.Dependencies {
				if done[dep] {
					continue
				}
				task.Status = "uncertain"
				task.Error = "prerequisite " + dep + " no longer has a valid completion"
				invalidate("task", task.ID, task.EvidenceRunID, task.Error)
				again = true
				break
			}
			for _, ref := range task.Continues {
				sourceTask, err := continuationSourceTask(s, ref)
				if err != nil || !continuationSourceReady(s, sourceTask, sourceFor(sourceTask.ChildRunID), task.ID) {
					if task.Status != "uncertain" {
						task.Status = "uncertain"
						task.Error = "continuation source identity or Action settlement changed"
						invalidate("task", task.ID, ref.TaskID, task.Error)
						again = true
					}
					break
				}
			}
		}
	}
	for i := range s.Assets {
		asset := &s.Assets[i]
		if asset.Coverage != "observed" && asset.Coverage != "verified" && asset.Coverage != "negative" {
			continue
		}
		predicate := asset.Predicate
		if asset.Coverage == "observed" {
			predicate = ""
		}
		valid := evidenceSupports(sourceFor(asset.SourceRunID), asset.EvidenceIDs, predicate)
		if asset.Coverage != "observed" && predicate == "" {
			valid = false
		}
		if !valid {
			asset.Coverage = "uncertain"
			invalidate("asset", asset.ID, asset.SourceRunID, "source execution evidence no longer supports coverage")
		}
	}
	refreshFrontier(&s.Plan)
	previous := s.Result
	statuses := make([]string, len(s.Evidence))
	for i := range s.Evidence {
		statuses[i] = s.Evidence[i].Verification
	}
	s.delegatedDescendantsRetired = false
	if s.Run.Responsibility == ResponsibilityCoordinator || s.Run.Responsibility == ResponsibilityWorker {
		s.delegatedDescendantsRetired = delegatedDescendantsRetired(s, sourceFor)
	}
	s.delegatedAcceptance = collectDelegatedAcceptance(s, sourceFor)
	modern := s.Run.Responsibility == ResponsibilityCoordinator || s.Run.Responsibility == ResponsibilityWorker
	for i := range s.Plan.Tasks {
		task := &s.Plan.Tasks[i]
		if task.ChildRunID == "" {
			continue
		}
		if taskDisposed(*task) && !modern && len(task.WorkItems) == 0 && len(task.Remaining) == 0 && len(task.Continues) == 0 {
			continue
		}
		if mergeRemainingWork(task, sourceFor(task.ChildRunID)) {
			changed = true
		}
	}
	refreshWorkProgress(s, sourceFor)
	refreshResult(s)
	for i, e := range s.Evidence {
		if statuses[i] == e.Verification {
			continue
		}
		changed = true
		if statuses[i] == "verified" {
			invalidate("evidence", e.ID, s.Run.ID, "execution ledger or artifact changed")
		}
	}
	return changed || previousWork != valueHash(s.Plan.WorkProgress) || !slices.Equal(previousFrontier, s.Plan.Frontier) || !reflect.DeepEqual(previous, s.Result) || previousVerification != valueHash(struct {
		Checks   []VerificationCheck
		Findings []Finding
	}{s.Checks, s.Findings})
}

// Bound encoded source payload plus hydrated message storage, conservatively
// counting shared strings on every occurrence. No cache survives this fence.
func snapshotNeedsReviewInputs(source *Snapshot) bool {
	for _, request := range source.Requests {
		if request.Purpose == "evidence_review" {
			return true
		}
	}
	for _, check := range source.Checks {
		if check.Review != nil {
			return true
		}
	}
	for _, finding := range source.Findings {
		if finding.Review != nil {
			return true
		}
	}
	return false
}

func (store *Store) provenanceSourceBytes(source *Snapshot) int64 {
	if store.sqlite {
		return largeSnapshotBytes + 1
	}
	info, err := os.Stat(filepath.Join(store.root, source.Run.ID+".json"))
	if err != nil {
		return largeSnapshotBytes + 1
	}
	return provenanceSnapshotBytes(source, info.Size())
}

func provenanceSnapshotBytes(source *Snapshot, encodedBytes int64) int64 {
	bytes := encodedBytes
	bytes += int64(cap(source.Requests)) * int64(unsafe.Sizeof(ModelRequest{}))
	for _, request := range source.Requests {
		// Source projections retain neither schema/manifest trees nor request
		// message bodies. Charge their actual retained payload, plus the typed
		// request/reference backing storage, instead of the omitted disk bytes.
		bytes += int64(cap(request.MessageRefs)) * int64(unsafe.Sizeof(""))
		if request.provenanceSkippedBytes > 0 {
			bytes -= request.provenanceSkippedBytes
		}
	}
	for _, request := range source.Requests {
		bytes += int64(cap(request.Messages)) * int64(unsafe.Sizeof(Message{}))
		for _, message := range request.Messages {
			bytes += int64(len(message.ID) + len(message.ParentID) + len(message.RequestID) + len(message.Role) + len(message.Content) + len(message.Thinking) + len(message.ToolCallID))
			bytes += int64(cap(message.ToolCalls)) * int64(unsafe.Sizeof(ToolCall{}))
			for _, call := range message.ToolCalls {
				bytes += int64(len(call.ID) + len(call.Name) + len(call.Arguments))
			}
			bytes += int64(cap(message.Attachments)) * int64(unsafe.Sizeof(InputAttachment{}))
			for _, attachment := range message.Attachments {
				bytes += int64(len(attachment.ID) + len(attachment.Name) + len(attachment.Hash) + len(attachment.MIMEType) + len(attachment.Source) + len(attachment.SourceRunID) + len(attachment.SourceMessageID) + len(attachment.Delivery) + len(attachment.Path) + len(attachment.dataURL))
			}
			if bytes > largeSnapshotBytes {
				return bytes
			}
		}
		if bytes > largeSnapshotBytes {
			return bytes
		}
	}
	return bytes
}
