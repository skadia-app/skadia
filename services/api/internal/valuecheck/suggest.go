package valuecheck

// SuggestedSource returns the source the notice offers to apply for a
// metric (the hint's "apply" action) and, for a recording-group sibling,
// its activity id. In order:
//
//  1. when the leading rule is dist_group_evidence or elev_group_evidence,
//     the group candidate of the sibling that rule's hit names (several
//     siblings may report equal values, so the id decides, not the value);
//     when that sibling has no group candidate nothing is suggested,
//     because the hint compares the file with that sibling and no other
//     candidate;
//  2. the replacement (a good natural candidate, see finish);
//  3. the metric's natural source (gps for distance, recording for
//     elevation and moving time) when such a candidate exists.
//
// A group-evidence hint comes first: it shows the file wrong against the
// sibling, and the own recording, though good, may lie nearer the file
// than the sibling. A distance hint of this kind never has a replacement
// (siblingEvidence needs an own gps candidate that is not good).
//
// A candidate of poor quality or of value zero is never suggested
// (suggestable): it does not describe the activity better than the file.
// The elevation model is never suggested: its value exists only once it
// is applied, and on elevation model altitude the natural recording
// candidate is absent. ok is false when nothing can be suggested.
func SuggestedSource(mr MetricResult) (src Source, sourceActivityID string, ok bool) {
	if lead := mr.ReasonCode; lead == RuleDistGroupEvidence || lead == RuleElevGroupEvidence {
		siblingID := ""
		for _, h := range mr.Rules {
			if h.Rule == lead {
				siblingID = h.SourceActivityID
				break
			}
		}
		for _, c := range mr.Candidates {
			if c.Source == SourceGroup && siblingID != "" && c.SourceActivityID == siblingID && suggestable(c) {
				return SourceGroup, c.SourceActivityID, true
			}
		}
		return "", "", false
	}
	if mr.Replacement != "" && mr.Replacement != SourceDEM {
		return mr.Replacement, "", true
	}
	natural := naturalSource(mr.Metric)
	for _, c := range mr.Candidates {
		if c.Source == natural && suggestable(c) {
			return natural, "", true
		}
	}
	return "", "", false
}

// suggestable reports whether c may be suggested: not of poor quality and
// not zero. The replacement always is (finish only picks a good candidate).
func suggestable(c Candidate) bool {
	return c.Quality.Tier != TierPoor && c.Value > 0
}

// naturalSource is the candidate a metric is corrected to by default.
func naturalSource(m Metric) Source {
	if m == MetricDistance {
		return SourceGPS
	}
	return SourceRecording
}
