package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gearcompat"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RemoveComponent soft-removes a component: sets status to 'stored', stamps
// removed_at, and closes any open component_assignment row. The component row
// is kept for history. A switched account records the removal in the workshop
// journal.
func (db *DB) RemoveComponent(ctx context.Context, id string) error {
	owner, proposed, err := db.componentOwner(ctx, id)
	if err != nil {
		return err
	}
	legacy := func() error { return db.removeLegacyComponent(ctx, id) }
	if proposed {
		return legacy()
	}
	return translateWorkshopWrite(ctx, db, owner, legacy, func() error {
		return db.removeComponentDerived(ctx, owner, id)
	})
}

func (db *DB) removeLegacyComponent(ctx context.Context, id string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin remove component: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE gear_components
		SET status = 'stored', removed_at = NOW()
		WHERE id = $1 AND status != 'retired'`, id)
	if err != nil {
		return fmt.Errorf("remove component: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrComponentNotFound
	}
	if _, err := tx.Exec(ctx, `
		UPDATE component_assignments
		SET removed_at = NOW()
		WHERE component_id = $1 AND removed_at IS NULL`, id); err != nil {
		return fmt.Errorf("close component assignment: %w", err)
	}
	return tx.Commit(ctx)
}

// UpdateComponentStatus transitions a component to a new status ('active',
// 'stored', or 'retired'). The UPDATE is scoped to components owned by userID
// via the gear table — callers therefore don't have to verify ownership
// separately for the status change.
//
// Side effects:
//   - stored / retired: stamp removed_at (if not already set) and close any
//     open component_assignments row.
//   - active: clear removed_at on gear_components and open a fresh
//     component_assignments row IF no open one already exists. This keeps
//     metric-attribution joins (LEFT JOIN component_assignments WHERE
//     removed_at IS NULL) returning the reactivated component.
func (db *DB) UpdateComponentStatus(ctx context.Context, id, userID, status string) error {
	if status != "active" && status != "stored" && status != "retired" {
		return fmt.Errorf("invalid component status %q", status)
	}
	return translateWorkshopWrite(ctx, db, userID, func() error {
		return db.updateLegacyComponentStatus(ctx, id, userID, status)
	}, func() error {
		return db.componentStatusDerived(ctx, userID, id, status)
	})
}

func (db *DB) updateLegacyComponentStatus(ctx context.Context, id, userID, status string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin update component status: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := RequireLegacyWorkshopTx(ctx, tx, userID); err != nil {
		return err
	}

	if err := UpdateComponentStatusTx(ctx, tx, id, userID, status); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateComponentStatusTx is UpdateComponentStatus in the caller's
// transaction, for accounts without a workshop journal.
func UpdateComponentStatusTx(ctx context.Context, tx pgx.Tx, id, userID, status string) error {
	// Scope the UPDATE by the owning user via the gear table.
	tag, err := tx.Exec(ctx, `
		UPDATE gear_components gc
		SET status = $2,
		    is_retired = $3,
		    removed_at = CASE
		        WHEN $2 IN ('stored', 'retired') THEN COALESCE(gc.removed_at, NOW())
		        WHEN $2 = 'active' THEN NULL
		        ELSE gc.removed_at
		    END
		FROM gear g
		WHERE gc.id = $1 AND gc.gear_id = g.id AND g.user_id = $4`,
		id, status, status == "retired", userID)
	if err != nil {
		return fmt.Errorf("update component status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrComponentNotFound
	}

	if status == "stored" || status == "retired" {
		if _, err := tx.Exec(ctx, `
			UPDATE component_assignments
			SET removed_at = NOW()
			WHERE component_id = $1 AND removed_at IS NULL`, id); err != nil {
			return fmt.Errorf("close component assignment: %w", err)
		}
	}

	if status == "active" {
		// Open a fresh assignment row if none is currently open. Idempotent on
		// repeated reactivation of an already-active component.
		if _, err := tx.Exec(ctx, `
			INSERT INTO component_assignments (component_id, gear_id, installed_at)
			SELECT gc.id, gc.gear_id, NOW()
			FROM gear_components gc
			WHERE gc.id = $1
			  AND NOT EXISTS (
			    SELECT 1 FROM component_assignments ca
			    WHERE ca.component_id = gc.id AND ca.removed_at IS NULL
			  )`, id); err != nil {
			return fmt.Errorf("open component assignment: %w", err)
		}
	}
	return nil
}

// TransferComponent moves a component from one gear to another, closing the
// current assignment and creating a new one. A switched account records the
// new mount in the workshop journal.
func (db *DB) TransferComponent(ctx context.Context, componentID, fromGearID, toGearID string) error {
	owner, proposed, err := db.componentOwner(ctx, componentID)
	if err != nil {
		return err
	}
	return translateWorkshopWrite(ctx, db, owner, func() error {
		return db.transferLegacyComponent(ctx, componentID, fromGearID, toGearID)
	}, func() error {
		if proposed {
			return db.moveComponentProposal(ctx, owner, componentID, toGearID)
		}
		return db.transferComponentDerived(ctx, owner, componentID, toGearID)
	})
}

func (db *DB) transferLegacyComponent(ctx context.Context, componentID, fromGearID, toGearID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Close current assignment
	_, err = tx.Exec(ctx,
		`UPDATE component_assignments SET removed_at = NOW() WHERE component_id = $1 AND removed_at IS NULL`,
		componentID,
	)
	if err != nil {
		return fmt.Errorf("close assignment: %w", err)
	}

	// Create new assignment
	_, err = tx.Exec(ctx,
		`INSERT INTO component_assignments (component_id, gear_id, installed_at)
		 VALUES ($1, $2, NOW())`,
		componentID, toGearID,
	)
	if err != nil {
		return fmt.Errorf("create assignment: %w", err)
	}

	// Update component's gear_id
	_, err = tx.Exec(ctx,
		`UPDATE gear_components SET gear_id = $1 WHERE id = $2`,
		toGearID, componentID,
	)
	if err != nil {
		return fmt.Errorf("update component gear: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transfer: %w", err)
	}

	// Update stats for both gears (outside tx, best-effort).
	// Ownership of both gears was verified by the handler before TransferComponent
	// was called (VerifyGearOwnership for toGearID, component-to-gear path for fromGearID).
	_ = db.UpdateGearStatsOwnerVerified(ctx, fromGearID)
	_ = db.UpdateGearStatsOwnerVerified(ctx, toGearID)

	return nil
}

// ComponentTransferEligibility holds the schema-relevant fields needed to
// decide whether a component may be transferred to a target gear.
type ComponentTransferEligibility struct {
	Component  gearcompat.Component
	TargetGear gearcompat.Gear
	// FromGearID is the current (source) gear the component is attached to.
	// Used by the handler to record the transfer correctly. It is empty for a
	// part in stock.
	FromGearID string
}

// GetComponentTransferEligibilityOwnerVerified fetches the schema-classification
// fields for componentID and the target gear's type key. Returns a non-nil error
// when either row is not found or the query fails.
//
// The caller MUST verify ownership of componentID and toGearID (e.g. via
// VerifyComponentOwnership / VerifyGearOwnership) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) GetComponentTransferEligibilityOwnerVerified(ctx context.Context, componentID, toGearID string) (ComponentTransferEligibility, error) {
	// Fetch component classification (type_key + preset_gear_type_key) and the
	// current gear's type in one query.
	var compTypeKey, presetGearTypeKey *string
	var sourceGearTypeKey string
	var fromGearID string
	var stock bool
	err := db.Pool.QueryRow(ctx,
		`SELECT gc.type_key, gc.preset_gear_type_key, coalesce(g.type,''), coalesce(g.id::text,''), `+workshopActiveSQL("gc.user_id")+`
		 FROM gear_components gc
		 LEFT JOIN gear g ON g.id = gc.gear_id AND g.user_id = gc.user_id
		 WHERE gc.id = $1`,
		componentID,
	).Scan(&compTypeKey, &presetGearTypeKey, &sourceGearTypeKey, &fromGearID, &stock)
	if err != nil {
		return ComponentTransferEligibility{}, fmt.Errorf("get component eligibility: %w", err)
	}
	// Only the workshop keeps parts that are on no gear.
	if fromGearID == "" && !stock {
		return ComponentTransferEligibility{}, ErrComponentNotFound
	}

	// Fetch target gear type.
	var targetTypeKey string
	err = db.Pool.QueryRow(ctx,
		`SELECT type FROM gear WHERE id = $1`,
		toGearID,
	).Scan(&targetTypeKey)
	if err != nil {
		return ComponentTransferEligibility{}, fmt.Errorf("get target gear type: %w", err)
	}

	comp := gearcompat.Component{
		SourceGearTypeKey: sourceGearTypeKey,
		PresetGearTypeKey: presetGearTypeKey,
	}
	if compTypeKey != nil {
		comp.TypeKey = *compTypeKey
	}

	return ComponentTransferEligibility{
		Component:  comp,
		TargetGear: gearcompat.Gear{TypeKey: targetTypeKey},
		FromGearID: fromGearID,
	}, nil
}

// GetComponentHistory returns the ordered assignment history of one of the
// user's components (most-recent first). After the takeover the workshop
// journal holds it; the recorded assignments end there.
func (db *DB) GetComponentHistory(ctx context.Context, userID, componentID string) (items []model.ComponentAssignment, err error) {
	err = withMaintenanceReader(ctx, db.Pool, userID, func(tx pgx.Tx) error {
		if items, err = readComponentAssignments(ctx, tx, userID, componentID); err != nil {
			return err
		}
		s, err := takenOverEvidence(ctx, tx, userID)
		if s == nil || err != nil {
			return err
		}
		items, err = s.componentHistory(componentID, items)
		return err
	})
	return items, err
}

func readComponentAssignments(ctx context.Context, q Querier, userID, componentID string) ([]model.ComponentAssignment, error) {
	rows, err := q.Query(ctx,
		`SELECT id, component_id, gear_id, installed_at::text, removed_at::text,
		 COALESCE(distance_m, 0), COALESCE(elevation_gain_m, 0),
		 COALESCE(elevation_loss_m, 0), COALESCE(moving_time_s, 0),
		 COALESCE(time_s, 0), COALESCE(activities_count, 0), notes,
		 COALESCE(attributes, '{}'::jsonb)
		 FROM component_assignments WHERE component_id = $1
		   AND EXISTS (SELECT FROM gear_components c WHERE c.id = component_id AND c.user_id = $2)
		 ORDER BY installed_at DESC`, componentID, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("get component history: %w", err)
	}
	defer rows.Close()

	var items []model.ComponentAssignment
	for rows.Next() {
		var a model.ComponentAssignment
		var attrsJSON []byte
		if err := rows.Scan(
			&a.ID, &a.ComponentID, &a.GearID, &a.InstalledAt, &a.RemovedAt,
			&a.DistanceM, &a.ElevationGainM, &a.ElevationLossM, &a.MovingTimeS,
			&a.TimeS, &a.ActivitiesCount, &a.Notes, &attrsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan component assignment: %w", err)
		}
		if len(attrsJSON) > 0 && string(attrsJSON) != "{}" {
			if err := json.Unmarshal(attrsJSON, &a.Attributes); err != nil {
				return nil, fmt.Errorf("scan component assignment attributes: %w", err)
			}
		}
		if a.Attributes == nil {
			a.Attributes = map[string]any{}
		}
		items = append(items, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get component history: %w", err)
	}
	if items == nil {
		items = []model.ComponentAssignment{}
	}
	return items, nil
}

// SwapComponentResult holds the result of an atomic component swap.
type SwapComponentResult struct {
	RetiredComponentID *string `json:"retired_component_id,omitempty"`
	NewComponentID     string  `json:"new_component_id"`
	SwapEventID        string  `json:"swap_event_id"`
}

// SwapGearComponent atomically retires oldComponentID (if provided), inserts
// newComponent at the position slotKey, and records a swap event. A part in
// place of another one goes where that one was. Runs inside a transaction. A
// switched account records all of it in the workshop journal; the swap event
// is then the entry that mounts the new part.
func (db *DB) SwapGearComponent(ctx context.Context, userID, gearID, slotKey string, oldComponentID *string, newCreate *model.GearComponentCreate, swapDate, swapReason *string) (*SwapComponentResult, error) {
	if err := ValidatePurchaseDate(newCreate.PurchaseDate); err != nil {
		return nil, err
	}
	return translateWorkshop(ctx, db, userID, func() (*SwapComponentResult, error) {
		return db.swapLegacyComponent(ctx, userID, gearID, slotKey, oldComponentID, newCreate, swapDate, swapReason)
	}, func() (*SwapComponentResult, error) {
		return db.swapComponentDerived(ctx, userID, gearID, strings.TrimSpace(slotKey), trimmedValue(oldComponentID), newCreate, trimmedValue(swapDate), trimmedValue(swapReason))
	})
}

func (db *DB) swapLegacyComponent(ctx context.Context, userID, gearID, slotKey string, oldComponentID *string, newCreate *model.GearComponentCreate, swapDate, swapReason *string) (*SwapComponentResult, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("swap component: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var retiredID, parentID *string
	if oldComponentID != nil && *oldComponentID != "" {
		// The old part gives up its position. The swap event keeps it.
		err := tx.QueryRow(ctx,
			`UPDATE gear_components c
			 SET is_retired = true, status = 'retired', removed_at = $1, slot_key = NULL
			 WHERE id = $2 AND gear_id = $3
			 RETURNING (SELECT p.id FROM gear_components p WHERE p.id = c.parent_component_id AND p.gear_id = $3)`,
			swapDate, *oldComponentID, gearID,
		).Scan(&parentID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("swap component: old component %s not found on gear %s", *oldComponentID, gearID)
		}
		if err != nil {
			return nil, fmt.Errorf("swap component: retire old: %w", err)
		}
		retiredID = oldComponentID
	}
	if parentID != nil && trimmedValue(newCreate.ParentComponentID) == "" {
		onParent := *newCreate
		onParent.ParentComponentID = parentID
		newCreate = &onParent
	}

	// Insert new component.
	created, err := CreateComponentTx(ctx, tx, gearID, newCreate)
	if err != nil {
		return nil, fmt.Errorf("swap component: insert new: %w", err)
	}
	newComponentID := created.ID

	// A position another active part still holds stays with that part.
	if _, err := tx.Exec(ctx, `UPDATE gear_components c SET slot_key = $2
		 WHERE c.id = $1 AND NOT EXISTS (SELECT FROM gear_components o
		       WHERE o.gear_id = c.gear_id AND o.id <> c.id AND o.status = 'active' AND o.slot_key = $2
		         AND o.parent_component_id IS NOT DISTINCT FROM c.parent_component_id)`, newComponentID, strings.TrimSpace(slotKey)); err != nil {
		return nil, fmt.Errorf("swap component: set position: %w", err)
	}

	// Record swap event.
	var swapEventID string
	err = tx.QueryRow(ctx,
		`INSERT INTO gear_component_swap_events
		  (user_id, gear_id, slot_key, retired_component_id, new_component_id, swap_date, swap_reason)
		 VALUES ($1, $2, $3, $4, $5, COALESCE($6::timestamptz, now()), $7)
		 RETURNING id`,
		userID, gearID, slotKey, retiredID, newComponentID, swapDate, swapReason,
	).Scan(&swapEventID)
	if err != nil {
		return nil, fmt.Errorf("swap component: insert swap event: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("swap component: commit: %w", err)
	}

	return &SwapComponentResult{
		RetiredComponentID: retiredID,
		NewComponentID:     newComponentID,
		SwapEventID:        swapEventID,
	}, nil
}
