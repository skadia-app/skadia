package database

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Use the same transaction as the rest of the takeover. Do not fetch a
// referenced interval through an event: ownership belongs to the component.
func loadLegacyServices(ctx context.Context, q Querier, userID, zone string, dst *workshop.LegacyServices) error {
	s := workshop.LegacyServices{Zone: zone}
	if err := legacyRows(ctx, q, userID, `
 SELECT i.id,c.id,i.name,i.interval_type,i.metric_key,i.interval_value,i.is_recurring,
        coalesce(i.last_service_at,`+legacyZeroTime+`),i.last_service_distance_m,i.last_service_metric_value,
        coalesce(i.next_due_at,`+legacyZeroTime+`)
 FROM gear_service_intervals i JOIN gear_components c ON c.id=i.component_id
 WHERE c.user_id=$1 ORDER BY i.id`, &s.Intervals); err != nil {
		return fmt.Errorf("read service intervals: %w", err)
	}
	if err := legacyRows(ctx, q, userID, `
 SELECT e.id,c.id,coalesce(e.interval_id::text,''),e.performed_at,e.distance_at_m,
        e.description,e.notes,e.metric_snapshot,coalesce(e.created_at,`+legacyZeroTime+`),
        ARRAY(SELECT d.id::text FROM gear_documents d WHERE d.user_id=$1 AND d.service_event_id=e.id
              AND d.doc_type IN ('invoice','receipt') ORDER BY d.id)
 FROM gear_service_events e JOIN gear_components c ON c.id=e.component_id
 WHERE c.user_id=$1 ORDER BY e.performed_at,e.created_at,e.id`, &s.Events); err != nil {
		return fmt.Errorf("read service events: %w", err)
	}
	parts := make(map[string]string, len(s.Intervals))
	for i := range s.Intervals {
		v := &s.Intervals[i]
		parts[v.ID] = v.PartID
		v.LastServiceAt = v.LastServiceAt.UTC()
		v.NextDueAt = v.NextDueAt.UTC()
	}
	for i := range s.Events {
		e := &s.Events[i]
		if e.IntervalID != "" && parts[e.IntervalID] != e.PartID {
			return fmt.Errorf("service interval belongs to a different component")
		}
		e.At = e.At.UTC()
		e.CreatedAt = e.CreatedAt.UTC()
	}
	*dst = s
	return nil
}
