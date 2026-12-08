package valuecheck

// SuggestedSource returns the source the notice offers to apply for a
// metric (the hint's "apply" action) and, for a recording-group sibling,
// its activity id. In order:
//
//  1. the replacement (a good natural candidate, see finish);
//  2. when the leading rule is dist_group_evidence, the group candidate of
//     the sibling that rule's hit names (several siblings may report equal
//     values, so the id decides, not the value); when that sibling has no
//     group candidate nothing is suggested, because the hint compares the
//     file with that sibling and no other candidate;
//  3. the metric's natural source (gps for distance, recording for
//     elevation and moving time) when such a candidate exists, whatever
//     its quality.
//
// The elevation model is never suggested: its value exists only once it
// is applied, and on elevation model altitude the natural recording
// candidate is absent. ok is false when nothing can be suggested.
func SuggestedSource(mr MetricResult) (src Source, sourceActivityID string, ok bool) {
	if mr.Replacement != "" && mr.Replacement != SourceDEM {
		return mr.Replacement, "", true
	}
	if mr.ReasonCode == RuleDistGroupEvidence {
		siblingID := ""
		for _, h := range mr.Rules {
			if h.Rule == RuleDistGroupEvidence {
				siblingID = h.SourceActivityID
				break
			}
		}
		for _, c := range mr.Candidates {
			if c.Source == SourceGroup && siblingID != "" && c.SourceActivityID == siblingID {
				return SourceGroup, c.SourceActivityID, true
			}
		}
		return "", "", false
	}
	natural := naturalSource(mr.Metric)
	for _, c := range mr.Candidates {
		if c.Source == natural {
			return natural, "", true
		}
	}
	return "", "", false
}

// naturalSource is the candidate a metric is corrected to by default.
func naturalSource(m Metric) Source {
	if m == MetricDistance {
		return SourceGPS
	}
	return SourceRecording
}
