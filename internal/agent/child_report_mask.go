package agent

import (
	"fmt"
	"strings"
)

func childMaskSourceFields(child *Snapshot) []string {
	return append([]string{child.Run.Goal, child.Result.Summary, child.Result.TerminalReason}, child.Result.ReproductionSteps...)
}

// Read the child and its parent's issued masks under one store lock. Hash the
// fixed render before usage refresh or live chain decoration changes its bytes.
func (s *Store) currentReportSource(id string) (Snapshot, []string, error) {
	unlock, err := s.acquireStoreLock()
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer unlock()
	child, err := s.verifySourceLocked(id, map[string]bool{}, readSourceOnly)
	if err != nil || child.Run.ParentRunID == "" {
		return child, nil, err
	}
	parent, err := s.loadRawLocked(child.Run.ParentRunID)
	if err != nil {
		return Snapshot{}, nil, err
	}
	for _, r := range parent.ChildReports {
		if r.ParentRunID != child.Run.ParentRunID || r.SourceRunID != id || len(r.ReportMask) == 0 {
			continue
		}
		hash := childReportHash(&child)
		next := ChildReport{ParentRunID: child.Run.ParentRunID, SourceRunID: id, SourceHash: hash, ReportPath: fmt.Sprintf("/api/runs/%s/export?format=report&source_hash=%s", id, hash)}
		raw := renderReportSnapshot(&child, nil, ChildReportReceipts(child, 0))
		values, ok := priorChildMaskValues(next, raw, childMaskSourceFields(&child), parent.ChildReports, child.Messages)
		if !ok {
			return Snapshot{}, nil, fmt.Errorf("current child display cannot verify its prior mask")
		}
		return child, values, nil
	}
	return child, nil, nil
}

// One field anchor per distinct omission, not a persisted secret or token hash.
// Prefer source fields over Markdown labels; the containing render line (or
// complete rendering for a cross-line omission) is the conservative fallback.
func childMaskFields(raw string, fields []string, spans [][2]int) map[string][][2]int {
	if len(spans) == 0 {
		return nil
	}
	pins := make(map[string][][2]int)
	seen := make(map[string]bool)
	for _, span := range spans {
		value := raw[span[0]:span[1]]
		if seen[value] {
			continue
		}
		seen[value] = true
		field, start := raw, span[0]
		if !strings.Contains(value, "\n") {
			line := strings.LastIndexByte(raw[:start], '\n') + 1
			field, _, _ = strings.Cut(raw[line:], "\n")
			start -= line
		}
		for _, f := range fields {
			if i := strings.Index(f, value); i >= 0 {
				field, start = f, i
				break
			}
		}
		key := reportFieldKey(field)
		pins[key] = append(pins[key], [2]int{start, start + len(value)})
	}
	return pins
}

func priorChildMaskValues(next ChildReport, raw string, fields []string, prior []ChildReport, history []Message) ([]string, bool) {
	pins := make(map[string][][2]int)
	var values []string
	for _, old := range prior {
		if old.ParentRunID != next.ParentRunID || old.SourceRunID != next.SourceRunID || len(old.ReportMask) == 0 {
			continue
		}
		if len(old.ReportFieldMasks) == 0 { // Pre-field receipt: replay only against its exact issued view.
			if old.SourceHash != next.SourceHash {
				return nil, false
			}
			view, ok := applyReportMask(raw, old.ReportMask)
			if !ok || old.ReportPath != next.ReportPath+"&view_sha256="+promptHash(view) {
				return nil, false
			}
			for _, span := range old.ReportMask {
				values = append(values, raw[span[0]:span[1]])
			}
			continue
		}
		for key, spans := range old.ReportFieldMasks {
			pins[key] = append(pins[key], spans...)
		}
	}
	visit := func(field string) {
		if len(pins) == 0 {
			return
		}
		key := reportFieldKey(field)
		for _, span := range pins[key] {
			if span[0] < 0 || span[1] <= span[0] || span[1] > len(field) {
				return
			}
			values = append(values, field[span[0]:span[1]])
		}
		delete(pins, key)
	}
	for _, field := range fields {
		visit(field)
	}
	if len(pins) != 0 {
		visit(raw)
		for _, line := range strings.Split(raw, "\n") {
			visit(line)
		}
	}
	for i := len(history) - 1; i >= 0 && len(pins) != 0; i-- {
		m := history[i]
		visit(m.Content)
		if m.Role == "assistant" {
			if claim := traceResultClaim(m.Content); claim != nil {
				visit(claim.Summary)
				visit(claim.TerminalReason)
				for _, step := range claim.ReproductionSteps {
					visit(step)
				}
			}
		}
	}
	return values, len(pins) == 0
}
