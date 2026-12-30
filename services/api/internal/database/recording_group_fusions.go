package database

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RecordingSeparation describes the action the user can confirm. Only a
// result and a source in the same group bind the two recordings together.
type RecordingSeparation struct {
	Action        string                  `json:"action"`
	ConnectedIDs  []string                `json:"connected_ids"`
	ReleaseIDs    []string                `json:"release_ids"`
	RevertResults []RecordingFusionResult `json:"revert_results"`
}

type RecordingFusionResult struct {
	ID           string    `json:"id"`
	DisplayTitle *string   `json:"display_title,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	DistanceM    *float64  `json:"distance_m,omitempty"`
}

type recordingFusions struct {
	parents map[string][]string
	results map[string]RecordingFusionResult
}

// Follow only links reachable from the displayed or locked recordings.
// UNION visits a link once, even with multiple fields, shared sources or
// malformed cycles. Both endpoints and the link must belong to this account.
func loadRecordingFusions(ctx context.Context, q Querier, userID string, ids []string) (recordingFusions, error) {
	f := recordingFusions{make(map[string][]string), make(map[string]RecordingFusionResult)}
	if len(ids) == 0 {
		return f, nil
	}
	rows, err := q.Query(ctx, `
		WITH RECURSIVE links(source_id, result_id) AS (
			SELECT NULL::uuid, id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])
			UNION
			SELECT l.result_id, r.id FROM links l
			JOIN activity_fusion_memberships m ON m.source_id=l.result_id AND m.user_id=$1
			JOIN activities r ON r.id=m.merged_id AND r.user_id=$1
		)
		SELECT l.source_id::text, a.id::text, NULLIF(`+ActivityDisplayTitleSQL("a")+`, ''), a.started_at, a.distance_m
		FROM links l JOIN activities a ON a.id=l.result_id AND a.user_id=$1
		WHERE l.source_id IS NOT NULL`, userID, ids)
	if err != nil {
		return f, err
	}
	var source string
	var result RecordingFusionResult
	_, err = pgx.ForEachRow(rows, []any{&source, &result.ID, &result.DisplayTitle, &result.StartedAt, &result.DistanceM}, func() error {
		f.parents[source] = append(f.parents[source], result.ID)
		f.results[result.ID] = result
		return nil
	})
	return f, err
}

// Shared sources form a DAG. Only a back edge to the current path is a
// cycle, including a result used as its own source.
func (f recordingFusions) cyclic(ids []string) bool {
	active, done := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if active[id] {
			return true
		}
		if done[id] {
			return false
		}
		active[id] = true
		if slices.ContainsFunc(f.parents[id], visit) {
			return true
		}
		delete(active, id)
		done[id] = true
		return false
	}
	return slices.ContainsFunc(ids, visit)
}

func (f recordingFusions) separation(ids []string) *RecordingSeparation {
	s := &RecordingSeparation{Action: "blocked", ConnectedIDs: []string{}, ReleaseIDs: []string{}, RevertResults: []RecordingFusionResult{}}
	if len(ids) == 0 || f.cyclic(ids) {
		return s
	}
	s.Action = "dissolve"
	connected := make(map[string]bool, len(ids))
	for _, id := range ids {
		connected[id] = false
	}
	var results []string
	for _, source := range ids {
		for _, result := range f.parents[source] {
			if _, member := connected[result]; member {
				connected[source], connected[result] = true, true
				results = append(results, result)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(connected)) {
		if connected[id] {
			s.ConnectedIDs = append(s.ConnectedIDs, id)
		} else {
			s.ReleaseIDs = append(s.ReleaseIDs, id)
		}
	}
	if len(results) != 0 {
		s.Action = "release"
		if len(s.ReleaseIDs) == 0 {
			s.Action = "revert"
		}
		s.RevertResults = f.outerResults(results)
	}
	return s
}

// Only the outermost results can be undone first. They may be outside the group.
func (f recordingFusions) outerResults(todo []string) []RecordingFusionResult {
	out := []RecordingFusionResult{}
	for id := range reachableRecordings(f.parents, todo) {
		if len(f.parents[id]) == 0 {
			out = append(out, f.results[id])
		}
	}
	slices.SortFunc(out, func(a, b RecordingFusionResult) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Resolve one page in the same snapshot used for its member list.
func recordingSeparations(ctx context.Context, tx pgx.Tx, userID string, members map[string][]string) (map[string]*RecordingSeparation, error) {
	if len(members) == 0 {
		return nil, nil
	}
	members = maps.Clone(members)
	// Reads show only owned activities. Compare with the full size without
	// reading any foreign IDs. Writers verify all members under row locks.
	rows, err := tx.Query(ctx, `SELECT m.group_id::text,count(*) FROM recording_group_members m
		JOIN recording_groups g ON g.id=m.group_id AND g.user_id=$1
		WHERE m.group_id=ANY($2::uuid[]) GROUP BY m.group_id`, userID, slices.Collect(maps.Keys(members)))
	if err != nil {
		return nil, err
	}
	var id string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&id, &count}, func() error {
		if len(members[id]) != count {
			members[id] = nil
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var ids []string
	for _, group := range members {
		ids = append(ids, group...)
	}
	f, err := loadRecordingFusions(ctx, tx, userID, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*RecordingSeparation, len(members))
	for id, group := range members {
		out[id] = f.separation(group)
	}
	return out, nil
}

// A path through an outside result cannot justify dissolving this group.
// Walk back from the selected result using only links within the group.
func (f recordingFusions) checkMultisportResult(result string, ids []string) error {
	s := f.separation(ids)
	switch s.Action {
	case "blocked":
		return ErrRecordingGroupsChanged
	case "dissolve":
		return ErrActivityInRecordingGroup
	case "release":
		return ErrUnmergedRecordings
	}
	sources := make(map[string][]string)
	for _, id := range ids {
		for _, parent := range f.parents[id] {
			sources[parent] = append(sources[parent], id)
		}
	}
	seen := reachableRecordings(sources, []string{result})
	if len(seen) != len(ids) {
		return ErrSeparateFusions
	}
	return nil
}

func reachableRecordings(sources map[string][]string, todo []string) map[string]bool {
	seen := map[string]bool{}

	for len(todo) > 0 {
		id := todo[0]
		todo = todo[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		todo = append(todo, sources[id]...)
	}
	return seen
}
