package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (db *DB) GetChainRotation(ctx context.Context, gearID string) (*model.ChainRotationGroup, error) {
	var g model.ChainRotationGroup
	err := db.Pool.QueryRow(ctx,
		`SELECT id, user_id, gear_id, name, swap_interval_km, swap_interval_hm,
		        swap_interval_metric_key, swap_interval_value, created_at::text
		 FROM chain_rotation_groups WHERE gear_id = $1`, gearID,
	).Scan(&g.ID, &g.UserID, &g.GearID, &g.Name, &g.SwapIntervalKM, &g.SwapIntervalHM,
		&g.SwapIntervalMetricKey, &g.SwapIntervalValue, &g.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get chain rotation: %w", err)
	}

	members, err := db.listChainMembers(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	g.Members = members
	return &g, nil
}

func (db *DB) listChainMembers(ctx context.Context, groupID string) ([]model.ChainRotationMember, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT m.id, m.group_id, m.component_id, COALESCE(gc.name, ''), m.position, m.is_active,
		 m.total_distance_m, m.total_elevation_gain_m, m.total_elevation_loss_m,
		 m.total_moving_time_s, m.total_time_s, m.total_activities, m.last_swapped_at::text
		 FROM chain_rotation_members m
		 LEFT JOIN gear_components gc ON gc.id = m.component_id
		 WHERE m.group_id = $1
		 ORDER BY m.position`, groupID,
	)
	if err != nil {
		return nil, fmt.Errorf("list chain members: %w", err)
	}
	defer rows.Close()

	var items []model.ChainRotationMember
	for rows.Next() {
		var m model.ChainRotationMember
		if err := rows.Scan(
			&m.ID, &m.GroupID, &m.ComponentID, &m.ComponentName, &m.Position, &m.IsActive,
			&m.TotalDistanceM, &m.TotalElevationGainM, &m.TotalElevationLossM,
			&m.TotalMovingTimeS, &m.TotalTimeS, &m.TotalActivities, &m.LastSwappedAt,
		); err != nil {
			return nil, fmt.Errorf("scan chain member: %w", err)
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list chain members: %w", err)
	}
	if items == nil {
		items = []model.ChainRotationMember{}
	}
	return items, nil
}

// ChainRotationGroupCreate is the input for creating a chain rotation group.
type ChainRotationGroupCreate struct {
	Name                  string   `json:"name"`
	SwapIntervalKM        *float64 `json:"swap_interval_km,omitempty"`
	SwapIntervalHM        *float64 `json:"swap_interval_hm,omitempty"`
	SwapIntervalMetricKey *string  `json:"swap_interval_metric_key,omitempty"`
	SwapIntervalValue     *float64 `json:"swap_interval_value,omitempty"`
	ComponentIDs          []string `json:"component_ids"`
}

func checkRotationMetric(key *string) error {
	if key != nil && !gearmetrics.Metric(*key).Is(gearmetrics.Rotation) {
		return ErrRotationMetric
	}
	return nil
}

// CreateChainRotation creates a rotation group of parts on the user's gear.
func (db *DB) CreateChainRotation(ctx context.Context, userID, gearID string, create *ChainRotationGroupCreate) (*model.ChainRotationGroup, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := CreateChainRotationTx(ctx, tx, userID, gearID, create); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit chain rotation: %w", err)
	}

	// Reload with members
	return db.GetChainRotation(ctx, gearID)
}

// CreateChainRotationTx creates a rotation group with its members in the
// caller's transaction and returns its ID.
func CreateChainRotationTx(ctx context.Context, tx pgx.Tx, userID, gearID string, create *ChainRotationGroupCreate) (string, error) {
	if err := checkRotationMetric(create.SwapIntervalMetricKey); err != nil {
		return "", err
	}
	var groupID string
	err := tx.QueryRow(ctx,
		`INSERT INTO chain_rotation_groups (user_id, gear_id, name, swap_interval_km, swap_interval_hm, swap_interval_metric_key, swap_interval_value)
		 SELECT $1, g.id, $3, $4, $5, $6, $7
		 FROM gear g
		 WHERE g.id = $2 AND g.user_id = $1
		 RETURNING id::text`,
		userID, gearID, create.Name, create.SwapIntervalKM, create.SwapIntervalHM,
		create.SwapIntervalMetricKey, create.SwapIntervalValue,
	).Scan(&groupID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrGearNotFound
		}
		return "", fmt.Errorf("create chain rotation: %w", err)
	}

	var validComponentCount int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*)
		   FROM gear_components
		  WHERE gear_id = $1
		    AND id = ANY($2::uuid[])`,
		gearID, create.ComponentIDs,
	).Scan(&validComponentCount); err != nil {
		return "", fmt.Errorf("validate chain members: %w", err)
	}
	if validComponentCount != len(create.ComponentIDs) {
		return "", ErrComponentNotFound
	}

	for i, compID := range create.ComponentIDs {
		isActive := i == 0 // First component is active
		_, err = tx.Exec(ctx,
			`INSERT INTO chain_rotation_members (group_id, component_id, position, is_active)
			 VALUES ($1, $2, $3, $4)`,
			groupID, compID, i+1, isActive,
		)
		if err != nil {
			return "", fmt.Errorf("create chain member: %w", err)
		}
	}
	return groupID, nil
}

// UpdateChainRotation replaces the swap intervals and renames the group when
// name is non-nil. A nil interval clears its column.
func (db *DB) UpdateChainRotation(ctx context.Context, userID, groupID string, name *string, intervalKM, intervalHM *float64, intervalMetricKey *string, intervalValue *float64) error {
	if err := checkRotationMetric(intervalMetricKey); err != nil {
		return err
	}
	b := newSetBuilder(1)
	if name != nil {
		b.Set("name", *name)
	}
	b.Set("swap_interval_km", intervalKM)
	b.Set("swap_interval_hm", intervalHM)
	b.Set("swap_interval_metric_key", intervalMetricKey)
	b.Set("swap_interval_value", intervalValue)

	args := append(b.Args(), groupID, userID)
	query := fmt.Sprintf(
		`UPDATE chain_rotation_groups SET %s WHERE id = $%d AND `+ownedRotation,
		b.Clause(), b.NextIdx(), b.NextIdx()+1,
	)
	tag, err := db.Pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update chain rotation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrChainRotationNotFound
	}
	return nil
}

// ownedRotation limits a statement on a group to gear of the user.
const ownedRotation = `gear_id IN (SELECT id FROM gear WHERE user_id = $%d)`

// DeleteChainRotation deletes the user's group and leaves its parts where
// they are.
func (db *DB) DeleteChainRotation(ctx context.Context, userID, groupID string) error {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM chain_rotation_groups WHERE id = $1 AND `+fmt.Sprintf(ownedRotation, 2), groupID, userID)
	if err != nil {
		return fmt.Errorf("delete chain rotation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrChainRotationNotFound
	}
	return nil
}

// SwapChain deactivates the current active member and activates the next one in position order.
func (db *DB) SwapChain(ctx context.Context, groupID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Find current active position
	var currentPos int
	var totalMembers int
	err = tx.QueryRow(ctx,
		`SELECT position FROM chain_rotation_members WHERE group_id = $1 AND is_active = true`, groupID,
	).Scan(&currentPos)
	if errors.Is(err, pgx.ErrNoRows) {
		currentPos = 0
	} else if err != nil {
		return fmt.Errorf("find active member: %w", err)
	}

	err = tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM chain_rotation_members WHERE group_id = $1`, groupID,
	).Scan(&totalMembers)
	if err != nil {
		return fmt.Errorf("count members: %w", err)
	}
	if totalMembers == 0 {
		return fmt.Errorf("no members in rotation")
	}

	// Deactivate current
	_, err = tx.Exec(ctx,
		`UPDATE chain_rotation_members SET is_active = false, last_swapped_at = NOW()
		 WHERE group_id = $1 AND is_active = true`, groupID,
	)
	if err != nil {
		return fmt.Errorf("deactivate current: %w", err)
	}

	// Activate next (wrap around)
	nextPos := currentPos%totalMembers + 1
	_, err = tx.Exec(ctx,
		`UPDATE chain_rotation_members SET is_active = true
		 WHERE group_id = $1 AND position = $2`, groupID, nextPos,
	)
	if err != nil {
		return fmt.Errorf("activate next: %w", err)
	}

	return tx.Commit(ctx)
}

func readChainRotation(ctx context.Context, q Querier, gearID string) (*model.ChainRotationGroup, error) {
	var g model.ChainRotationGroup
	err := q.QueryRow(ctx,
		`SELECT id, user_id, gear_id, name, swap_interval_km, swap_interval_hm,
		        swap_interval_metric_key, swap_interval_value, created_at::text
		 FROM chain_rotation_groups WHERE gear_id = $1`, gearID,
	).Scan(&g.ID, &g.UserID, &g.GearID, &g.Name, &g.SwapIntervalKM, &g.SwapIntervalHM,
		&g.SwapIntervalMetricKey, &g.SwapIntervalValue, &g.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get chain rotation: %w", err)
	}

	// Older records hold the limit in one of two plain columns. State it the
	// same way for all; contradicting columns stay as recorded.
	recorded := workshop.LegacyInterval{Value: g.SwapIntervalValue, KM: g.SwapIntervalKM, HM: g.SwapIntervalHM}
	if g.SwapIntervalMetricKey != nil {
		recorded.Metric = workshop.Metric(*g.SwapIntervalMetricKey)
	}
	if interval, err := recorded.Decode(); err == nil {
		setLegacyInterval(&g, interval)
	}

	members, err := listChainMembers(ctx, q, g.ID)
	if err != nil {
		return nil, err
	}
	g.Members = members
	return &g, nil
}

func listChainMembers(ctx context.Context, q Querier, groupID string) ([]model.ChainRotationMember, error) {
	rows, err := q.Query(ctx,
		`SELECT m.id, m.group_id, m.component_id, COALESCE(gc.name, ''), m.position, m.is_active,
		 m.total_distance_m, m.total_elevation_gain_m, m.total_elevation_loss_m,
		 m.total_moving_time_s, m.total_time_s, m.total_activities, m.last_swapped_at::text
		 FROM chain_rotation_members m
		 LEFT JOIN gear_components gc ON gc.id = m.component_id
		 WHERE m.group_id = $1
		 ORDER BY m.position`, groupID,
	)
	if err != nil {
		return nil, fmt.Errorf("list chain members: %w", err)
	}
	defer rows.Close()

	var items []model.ChainRotationMember
	for rows.Next() {
		var m model.ChainRotationMember
		if err := rows.Scan(
			&m.ID, &m.GroupID, &m.ComponentID, &m.ComponentName, &m.Position, &m.IsActive,
			&m.TotalDistanceM, &m.TotalElevationGainM, &m.TotalElevationLossM,
			&m.TotalMovingTimeS, &m.TotalTimeS, &m.TotalActivities, &m.LastSwappedAt,
		); err != nil {
			return nil, fmt.Errorf("scan chain member: %w", err)
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list chain members: %w", err)
	}
	if items == nil {
		items = []model.ChainRotationMember{}
	}
	return items, nil
}
