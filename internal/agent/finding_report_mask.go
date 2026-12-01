package agent

import "fmt"

func findingReportCandidate(s *Snapshot, id string) (*reportCandidate, error) {
	for _, c := range reportCandidates(s) {
		if c.source.Kind == "finding" && c.source.SubjectID == id {
			return &c, nil
		}
	}
	return nil, fmt.Errorf("masked finding source unavailable: %s", id)
}

// Web submissions replace the only copy of the old business fields. Recover
// omissions before replacement, while the receipt and its source coexist.
func replacedFindingSecrets(s *Snapshot, id string) ([]string, error) {
	var current *reportCandidate
	var fields map[string]string
	var values []string
	for _, r := range s.Reports {
		if r.Kind != "finding" || r.SubjectID != id || len(r.MaskSpans) == 0 {
			continue
		}
		if current == nil {
			var err error
			current, err = findingReportCandidate(s, id)
			if err != nil {
				return nil, err
			}
			fields = map[string]string{}
			addMaskFields(fields, current)
		}
		var exact *reportCandidate
		if len(r.MaskSpans["zh-CN"])+len(r.MaskSpans["en"]) > 0 {
			exact = receiptCandidate(s, current, r)
			v, err := wholeMaskValues(exact, r)
			if err != nil {
				return nil, err
			}
			values = append(values, v...)
		}
		for key, spans := range r.MaskSpans {
			if key == "zh-CN" || key == "en" {
				continue
			}
			text, ok := fields[key]
			if !ok {
				if exact == nil {
					exact = receiptCandidate(s, current, r)
				}
				if exact != nil {
					addMaskFields(fields, exact)
					text, ok = fields[key]
				}
			}
			if !ok {
				return nil, fmt.Errorf("previous finding %s field no longer verifiable (receipt %s)", id, r.ID)
			}
			if _, ok := applyReportMask(text, spans); !ok {
				return nil, fmt.Errorf("invalid finding field mask in receipt %s", r.ID)
			}
			for _, span := range spans {
				values = append(values, text[span[0]:span[1]])
			}
		}
	}
	return values, nil
}

func addMaskFields(fields map[string]string, c *reportCandidate) {
	body, _ := c.bodies()
	for _, v := range reportFields(*c, body) {
		fields[reportFieldKey(v)] = v
	}
}
