package database

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

const openingReplacement = "openingReplacement"

type openingAlternative struct {
	Choice string           `json:"choice"`
	Origin *workshop.Target `json:"origin,omitempty"`
	Value  *float64         `json:"value,omitempty"`
	At     time.Time        `json:"at,omitzero"`
	Total  float64          `json:"total"`
}

// Answer only questions generated for this request. Remaining decisions
// go through the usual checks for other changes, including unknown keys.
func (s *workshopSnapshot) planOpenings(preview *WorkshopPreview, decisions map[string]string) (map[string]string, error) {
	remaining := maps.Clone(decisions)
	err := s.projection.PlanOpenings(preview.Operations, func(op workshop.Operation, metric workshop.Metric, options []workshop.OpeningAlternative) (workshop.LegacyReference, error) {
		key := "opening:" + op.Supersedes + ":" + string(metric)
		answer, answered := remaining[key]
		issue := WorkshopIssue{Key: key, Code: openingReplacement, Target: op.Target, Severity: WorkshopBlocking, Scope: WorkshopIssueChange}
		var alternatives []openingAlternative
		var none workshop.LegacyReference
		for _, option := range options {
			a := openingAlternative{Choice: "none"}
			if option.Reference.Kind == "none" {
				none = option.Reference
			} else {
				token, err := workshopDigest(key, option)
				if err != nil {
					return none, err
				}
				a.Choice, a.Origin, a.Value, a.At = token, &option.Target, &option.Value, option.At
			}
			if answered && answer == a.Choice {
				delete(remaining, key)
				return option.Reference, nil
			}
			issue.Choices = append(issue.Choices, a.Choice)
			alternatives = append(alternatives, a)
		}
		if answered {
			return none, invalidWorkshop(WorkshopInvalidDecision, nil)
		}
		issue.Parameters = map[string]any{"metric": metric, "alternatives": alternatives}
		preview.Issues = append(preview.Issues, issue)
		// With the question still open, show only proven usage. The
		// blocking issue prevents committing this provisional projection.
		return none, nil
	})
	if err != nil && !errors.Is(err, ErrWorkshopInvalid) {
		err = s.contradictsHistory(err)
	}
	return remaining, err
}

// Calculate with the proposed mounts and assignments, using exactly the
// same cutoff and counter rules as the confirmed projection.
func (preview WorkshopPreview) openingTotals(index workshop.UsageIndex) error {
	for _, issue := range preview.Issues {
		if issue.Code != openingReplacement {
			continue
		}
		metric := issue.Parameters["metric"].(workshop.Metric)
		options := issue.Parameters["alternatives"].([]openingAlternative)
		for i, option := range options {
			q := workshop.CounterQuery{Target: issue.Target, Mode: workshop.Lifetime}
			if option.Value != nil {
				q.Openings = map[workshop.Metric]workshop.Opening{metric: {Target: issue.Target, At: option.At, Value: *option.Value, Source: "preview"}}
			}
			counts, err := index.Counters(q)
			if err != nil {
				return err
			}
			options[i].Total = counts[metric].Value
		}
	}
	return nil
}

func (preview *WorkshopPreview) checkOpeningCoverage(before, after workshop.Projection, index workshop.UsageIndex) {
	for _, change := range preview.Impact {
		for _, metric := range workshop.UsageMetrics() {
			ids := after.OpeningConflicts(before, index, change.Target, metric)
			if len(ids) == 0 {
				continue
			}
			slices.Sort(ids)
			preview.Issues = append(preview.Issues, WorkshopIssue{
				Code: "mergeOpeningCoverage", Key: "coverage:" + change.Target.ID + ":" + string(metric), Target: change.Target,
				Severity: WorkshopBlocking, Scope: WorkshopIssueChange,
				Parameters: map[string]any{"metric": metric, "openingAt": after.Openings[change.Target][metric].At, "activityIds": slices.Compact(ids)},
			})
		}
	}
}

func (s *workshopSnapshot) explainOpeningConflict(preview WorkshopPreview, usage *workshop.UsageIndex, target workshop.Target, shareAt time.Time, parameters map[string]any) error {
	if shareAt.IsZero() && !slices.ContainsFunc(preview.Issues, func(i WorkshopIssue) bool { return i.Code == openingReplacement }) {
		return nil
	}
	// If replay stopped before usage resolution, only the previously
	// confirmed activities are available to explain the contradiction.
	if usage == nil {
		u, err := s.usage(s.projection)
		if err != nil {
			return err
		}
		usage = &u.index
	}
	if !shareAt.IsZero() {
		var ids []string
		for u := range usage.Uses(workshop.CounterQuery{Target: target, End: shareAt}) {
			ids = append(ids, u.ActivityID)
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			parameters["activityIds"] = slices.Compact(ids)
		}
	}
	return preview.openingTotals(*usage)
}
