package database

import (
	"cmp"
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (s *workshopSnapshot) checkAnchors(ctx context.Context, q Querier, p workshop.Projection, changes []workshop.Operation) ([]WorkshopIssue, error) {
	if len(p.Anchors) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(p.Anchors))
	for _, a := range p.Anchors {
		ids = append(ids, a.ActivityID)
	}
	rows, err := q.Query(ctx, `SELECT id,started_at,ended_at FROM activities WHERE user_id=$1 AND id=ANY($2::uuid[])`, s.owner, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type boundary struct{ start, end *time.Time }
	times := map[string]boundary{}
	for rows.Next() {
		var id string
		var b boundary
		if err := rows.Scan(&id, &b.start, &b.end); err != nil {
			return nil, err
		}
		times[id] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	proposed := map[string]bool{}
	for _, op := range changes {
		proposed[op.ID] = true
	}
	var issues []WorkshopIssue
	for _, a := range p.Anchors {
		b, ok := times[a.ActivityID]
		current := b.start
		if a.Boundary == "end" {
			current = b.end
		}
		if current != nil && current.Equal(a.At) {
			continue
		}
		if proposed[a.OperationID] {
			if !ok {
				return nil, ErrWorkshopTarget
			}
			return nil, invalidWorkshop(WorkshopInvalidActivity, nil)
		}
		// A proposed change with a moved anchor fails above; this one
		// belongs to a recorded change.
		issues = append(issues, WorkshopIssue{Key: "anchor:" + a.OperationID, Code: "activity_time_changed", Target: cmp.Or(p.Merges[a.Target], a.Target), Severity: WorkshopWarning, Scope: WorkshopIssueExisting,
			Parameters: map[string]any{"operationId": a.OperationID, "activityId": a.ActivityID, "boundary": a.Boundary, "at": a.At, "current": current}})
	}
	return issues, nil
}
