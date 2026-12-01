package agent

import (
	"fmt"
	"strings"
)

// Existing delivery instructions may be the last exact copy of an earlier
// source. A label or declared digest alone never authenticates that copy.
func receiptCandidate(s *Snapshot, current *reportCandidate, r ReportArchive) *reportCandidate {
	if current != nil {
		if current.matchesDocument(r) {
			return current
		}
		if current.legacy.matchesDocument(r) {
			return current.legacy
		}
	}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := &s.Messages[i]
		raw, ok := strings.CutPrefix(m.Content, reportDeliveryInstruction)
		if m.Role != "user" || !ok {
			continue
		}
		var docs []reportDeliveryDocument
		if decodeToolJSON([]byte(raw), &docs) != nil {
			continue
		}
		for _, d := range docs {
			if d.SourceDigest != r.SourceDigest || d.Kind != r.Kind || d.SubjectID != r.SubjectID {
				continue
			}
			c := reportCandidate{format: r.FormatVersion, source: d.Source, original: d.Original, text: &d.Existing}
			if c.matchesDocument(r) {
				return &c
			}
		}
	}
	return nil
}

func wholeMaskValues(c *reportCandidate, r ReportArchive) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("masked report %s has no verifiable source and document", r.ID)
	}
	body, _ := c.bodies()
	var values []string
	for _, language := range []string{"zh-CN", "en"} {
		spans := r.MaskSpans[language]
		if len(spans) == 0 {
			continue
		}
		text := body.ZhCN
		if language == "en" {
			text = body.En
		}
		raw, ok := renderReportProjection(*c, r, language, text)
		view, valid := applyReportMask(raw, spans)
		if !ok || !valid {
			return nil, fmt.Errorf("invalid %s mask in report %s", language, r.ID)
		}
		hash := promptHash(view)
		matched := false
		for _, ref := range r.Files {
			if strings.HasSuffix(ref.Name, "."+language+".md") && ref.Hash == hash && ref.Bytes == int64(len(view)) {
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("masked report %s does not match its issued %s file", r.ID, language)
		}
		for _, span := range spans {
			values = append(values, raw[span[0]:span[1]])
		}
	}
	return values, nil
}

// An omission belongs to the run: its value can recur in another finding,
// in an operator constraint, or in either language of a new fixed file.
func historicalReportSecrets(s *Snapshot, fields []string, payloads ...[]byte) ([]string, error) {
	values, err := receiptSecretsFor(s, fields, payloads...)
	if err != nil {
		return nil, err
	}
	var candidates []reportCandidate
	for _, r := range s.Reports {
		if len(r.MaskSpans["zh-CN"])+len(r.MaskSpans["en"]) == 0 {
			continue
		}
		if candidates == nil {
			candidates = reportCandidates(s)
		}
		var current *reportCandidate
		for i := range candidates {
			c := &candidates[i]
			if c.source.Kind == r.Kind && c.source.SubjectID == r.SubjectID {
				current = c
				break
			}
		}
		v, err := wholeMaskValues(receiptCandidate(s, current, r), r)
		if err != nil {
			return nil, err
		}
		values = append(values, v...)
	}
	return values, nil
}
