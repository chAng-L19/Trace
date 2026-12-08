package agent

// These internal types are assigned only after a matching assets call. Arbitrary
// JSON keys, including *_ids, cannot opt into exact-reference retention.
type summaryReferenceIDs []string
type summaryProtocolString string

func summaryAssetsReferences(value any) {
	result, ok := value.(map[string]any)
	if !ok {
		return
	}
	stdout, ok := result["stdout"].(string)
	if !ok {
		return
	}
	var payload map[string]any
	if decodeToolJSON([]byte(stdout), &payload) != nil || payload == nil {
		return
	}
	for _, collection := range []string{"assets", "relations"} {
		records, ok := payload[collection].([]any)
		if !ok {
			continue
		}
		for _, entry := range records {
			record, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if ids, ok := record["evidence_ids"].([]any); ok {
				references := make(summaryReferenceIDs, 0, len(ids))
				for _, id := range ids {
					text, valid := id.(string)
					if !valid || text == "" {
						break
					}
					references = append(references, text)
				}
				if len(references) == len(ids) {
					record["evidence_ids"] = references
				}
			}
			fields := []string{"id", "parent_id", "source_run_id", "source_task_id", "coverage"}
			if collection == "relations" {
				fields = []string{"from", "to", "kind"}
			}
			for _, field := range fields {
				if text, ok := record[field].(string); ok {
					record[field] = summaryProtocolString(text)
				}
			}
		}
	}
	result["stdout"] = payload
}
