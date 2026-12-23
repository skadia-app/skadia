package dataimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A label or a display number cannot identify an object across accounts.
// Scope the restored ID to the source account, record kind, original UUID
// and destination. This also makes retries of a committed phase converge.
type workshopOrigins struct {
	existing map[string]bool
	seen     map[string]bool
	table    string
}

func loadWorkshopOrigins(ctx context.Context, tx pgx.Tx, table, userID string) (*workshopOrigins, error) {
	var owner string
	switch table {
	case "gear", "gear_components", "chain_rotation_groups", "gear_documents", "gear_component_swap_events", "gear_schema_definitions":
		owner = "user_id=$1"
	case "component_assignments", "gear_service_events", "gear_service_intervals":
		owner = "component_id IN (SELECT id FROM gear_components WHERE user_id=$1)"
	case "chain_rotation_members":
		owner = "group_id IN (SELECT id FROM chain_rotation_groups WHERE user_id=$1)"
	case "bike_setups":
		owner = "gear_id IN (SELECT id FROM gear WHERE user_id=$1)"
	default:
		return nil, nil
	}
	rows, err := tx.Query(ctx, "SELECT id::text FROM "+pgx.Identifier{table}.Sanitize()+" WHERE "+owner, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	o := &workshopOrigins{table: table, existing: map[string]bool{}, seen: map[string]bool{}}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		o.existing[id] = true
	}
	return o, rows.Err()
}

func (o *workshopOrigins) resolve(ids *IDMap, old string) (string, bool, error) {
	key := normalizeIDKey(old)
	if key == "" || key == ids.sourceUserID || o.seen[key] {
		return "", false, fmt.Errorf("missing or duplicate %s source identity", o.table)
	}
	o.seen[key] = true
	if ids.sourceUserID == "" {
		return "", false, fmt.Errorf("missing source account for %s", o.table)
	}
	if ids.sourceUserID == normalizeIDKey(ids.targetUserID) && o.existing[key] {
		return key, true, nil
	}
	parts := []string{"workshop", normalizeIDKey(ids.targetUserID), ids.sourceUserID, o.table, key}
	restored := uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join(parts, "\x00"))).String()
	return restored, o.existing[restored], nil
}
