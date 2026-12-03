package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

func chainEvidenceDependency(s Snapshot, source string, selected map[string]Evidence) string {
	for _, chain := range s.EvidenceChains {
		for _, step := range chain.Steps {
			if step.RunID == source {
				if _, ok := selected[step.EvidenceID]; ok {
					return "证据链 " + chain.Name
				}
			}
		}
	}
	return ""
}

func evidenceChainDefinitions() []ToolDefinition {
	str := map[string]string{"type": "string"}
	step := map[string]any{"type": "object", "properties": map[string]any{"run_id": str, "evidence_id": str, "label": map[string]string{"type": "string", "description": "Role of this actual source operation in the verification sequence; preserve its original inputs and outputs. The Store records the source content hash."}}, "required": []string{"evidence_id"}}
	ref := map[string]any{"type": "object", "properties": map[string]any{"source_run_id": str, "chain_id": str, "purpose": str}, "required": []string{"source_run_id", "chain_id"}}
	var out []ToolDefinition
	for _, tool := range []struct {
		name, description string
		properties        map[string]any
		required          []string
	}{
		{"evidence_chain_create", "Collect ordered actual operations into ONE reusable evidence chain. To absorb new success/failure experience, create a new immutable variant with the existing method_id, derived_from source chain IDs, applicability and lesson. Keep competing methods and old versions; never rewrite historical evidence or claim a composed multi-run path was executed end to end. This does not execute commands or establish semantic success.", map[string]any{"name": str, "summary": str, "method_id": str, "variant": map[string]string{"type": "string", "description": "Name this approach or revision; keep earlier versions and identify source chains in derived_from."}, "applicability": map[string]string{"type": "string", "description": "Observed environment fingerprints and versions, prerequisites, and exclusion conditions; distinguish observed facts from assumptions."}, "lesson": map[string]string{"type": "string", "description": "Evidence-backed effective and ineffective routes, verification steps, success and failure criteria, and unresolved questions; reference source steps and do not invent observations."}, "derived_from": map[string]any{"type": "array", "items": ref}, "steps": map[string]any{"type": "array", "items": step}}, []string{"name", "summary", "steps"}},
		{"evidence_chain_search", "Search saved chain metadata (limit 1..50). Use scoped=true with before/limit to page this Run's chains and original pins, including stale sources. Open current details and source diagnostics with evidence_chain_read(run_id,chain_id). References are not new execution.", map[string]any{"query": str, "limit": map[string]string{"type": "integer"}, "scoped": map[string]string{"type": "boolean"}, "before": str}, []string{}},
		{"evidence_chain_read", "Read a reusable evidence chain and independently expandable original operations/inputs/results. Return current source content and diagnostics for changed historical hashes. Source run_id is required for cross-run chains; omitted means this run. Prior source data is not new execution evidence, never use another run's bare evidence IDs in local checks.", map[string]any{"run_id": str, "chain_id": str}, []string{"chain_id"}},
		{"evidence_chain_reference", "Reuse an existing chain by its source run and chain ID. The Store records the current source hash. Describe the task/conclusion it supports in purpose. Reference only: no command replay and no new execution evidence. Read the chain before using its observations.", map[string]any{"source_run_id": str, "chain_id": str, "purpose": str}, []string{"source_run_id", "chain_id"}},
	} {
		d := ToolDefinition{Type: "function"}
		d.Function.Name, d.Function.Description = tool.name, tool.description
		d.Function.Parameters = map[string]any{"type": "object", "properties": tool.properties, "required": tool.required}
		out = append(out, d)
	}
	return out
}

func (a *Agent) evidenceChainBuiltin(id string, call ToolCall) (any, error) {
	switch call.Name {
	case "evidence_chain_search":
		var in struct {
			Query  string `json:"query"`
			Limit  int    `json:"limit"`
			Before string `json:"before"`
			Scoped bool   `json:"scoped"`
		}
		if err := decodeBuiltin(call.Arguments, &in); err != nil {
			return nil, err
		}
		if in.Scoped {
			if in.Limit == 0 {
				in.Limit = 10
			}
			if in.Limit > 50 {
				return nil, fmt.Errorf("limit must be 1..50")
			}
			page, err := a.store.EvidenceChainPage(id, true, in.Query, in.Before, in.Limit)
			if err != nil {
				return nil, err
			}
			type pinnedHit struct {
				EvidenceChainSearchHit
				Purpose      string `json:"purpose,omitempty"`
				SourceStatus string `json:"source_status"`
			}
			hits := make([]pinnedHit, 0, len(page.Items))
			for _, row := range page.Items {
				hit := chainSearchHit(row)
				if row.Reference {
					hit.ChainHash = row.ExpectedHash
				}
				hits = append(hits, pinnedHit{hit, row.Purpose, row.SourceStatus})
			}
			return map[string]any{"chains": hits, "total": page.Total, "next_before": page.NextBefore}, nil
		}
		if in.Before != "" {
			return nil, fmt.Errorf("before requires scoped=true")
		}
		matches, total, err := a.store.SearchEvidenceChains(in.Query, in.Limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"chains": matches, "total": total}, nil
	case "evidence_chain_create":
		var chain EvidenceChain
		if err := decodeBuiltin(call.Arguments, &chain); err != nil {
			return nil, err
		}
		entry, err := a.store.CreateEvidenceChain(id, chain)
		entry.Operations = nil // No repeated stdout in the planning context.
		return entry, err
	case "evidence_chain_read":
		var in struct {
			RunID     string `json:"run_id"`
			ChainID   string `json:"chain_id"`
			ChainHash string `json:"chain_hash"`
		}
		if err := decodeBuiltin(call.Arguments, &in); err != nil {
			return nil, err
		}
		if in.RunID == "" {
			in.RunID = id
		}
		entry, err := a.store.GetEvidenceChain(in.RunID, in.ChainID)
		if err == nil && in.ChainHash != "" {
			entry.ExpectedHash = in.ChainHash
			if in.ChainHash != entry.Chain.ContentHash && entry.Verification != "invalid" {
				entry.SourceStatus, entry.SourceReason = "changed", "来源链 hash 与旧引用不同；返回当前内容"
			}
		}
		return entry, err
	case "evidence_chain_reference":
		var ref EvidenceChainReference
		if err := decodeBuiltin(call.Arguments, &ref); err != nil {
			return nil, err
		}
		snap, err := a.store.ReferenceEvidenceChain(id, ref)
		if err != nil {
			return nil, err
		}
		for _, saved := range snap.EvidenceChainRefs {
			if saved.SourceRunID == ref.SourceRunID && saved.ChainID == ref.ChainID {
				return saved, nil
			}
		}
		return nil, fmt.Errorf("evidence chain reference was not saved")
	}
	return nil, fmt.Errorf("unknown evidence chain operation")
}

func chainContext(s *Snapshot) string {
	if len(s.EvidenceChains) == 0 && len(s.EvidenceChainRefs) == 0 {
		return ""
	}
	// Recent explicit selections, not an inventory of automatically frozen
	// conclusions. Paginated search/read remain the source of full details.
	const maxEntries = 3
	var recent []EvidenceChainReference
	for i := len(s.EvidenceChainRefs) - 1; i >= 0 && len(recent) < maxEntries; i-- {
		ref := s.EvidenceChainRefs[i]
		ref.Purpose = chainSearchPreview(ref.Purpose, 100)
		recent = append(recent, ref)
	}
	for i := len(s.EvidenceChains) - 1; i >= 0 && len(recent) < maxEntries; i-- {
		c := &s.EvidenceChains[i]
		if strings.HasPrefix(c.MethodID, "auto-") {
			continue
		}
		recent = append(recent, EvidenceChainReference{SourceRunID: s.Run.ID, ChainID: c.ID, ChainHash: c.ContentHash, Purpose: chainSearchPreview(c.Name, 100)})
	}
	if len(recent) == 0 {
		return ""
	} // Automatic-only history is searchable, never a required prefix.
	raw, _ := json.Marshal(map[string]any{"local_count": len(s.EvidenceChains), "ref_count": len(s.EvidenceChainRefs), "recent": recent})
	return "Saved chain index (not new evidence). evidence_chain_search(scoped=true) pages all local chains and original pins. Read current content with source run and chain ID; historical hash changes are diagnostic. References do not establish new execution.\n" + string(raw)
}
