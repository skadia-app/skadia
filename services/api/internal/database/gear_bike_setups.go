package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

const bikeSetupCols = `id, gear_id, name, rider_weight_kg, intended_use, notes,
	suspension_front, suspension_rear, tires, contact_points, brakes, drivetrain,
	is_active, component_snapshot, created_at::text, updated_at::text`

func scanBikeSetup(row pgx.Row) (*model.BikeSetup, error) {
	return scanOptionalRow(row, scanBikeSetupRow)
}

func scanBikeSetupRow(s *model.BikeSetup, row pgx.Row) error {
	return row.Scan(
		&s.ID, &s.GearID, &s.Name, &s.RiderWeightKg, &s.IntendedUse, &s.Notes,
		&s.SuspensionFront, &s.SuspensionRear, &s.Tires, &s.ContactPoints, &s.Brakes, &s.Drivetrain,
		&s.IsActive, &s.ComponentSnapshot, &s.CreatedAt, &s.UpdatedAt,
	)
}

// componentSnapshotEnvelope is the versioned JSONB envelope stored in
// bike_setups.component_snapshot. Version 1 fields must never be renamed;
// future versions add new top-level fields.
type componentSnapshotEnvelope struct {
	Version    int                   `json:"version"`
	CapturedAt string                `json:"captured_at"` // RFC3339
	Components []componentSnapshotV1 `json:"components"`
}

type componentSnapshotV1 struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Type              string          `json:"type"`
	TypeKey           *string         `json:"type_key,omitempty"`
	SlotKey           *string         `json:"slot_key,omitempty"`
	Brand             *string         `json:"brand,omitempty"`
	Model             *string         `json:"model,omitempty"`
	Attributes        json.RawMessage `json:"attributes,omitempty"`
	PresetGearTypeKey *string         `json:"preset_gear_type_key,omitempty"`
	InstalledAt       *string         `json:"installed_at,omitempty"`
	RemovedAt         *string         `json:"removed_at,omitempty"`
	Status            string          `json:"status"`
}

// buildComponentSnapshotForGear captures the current gear_components state for
// the given gearID and serialises it as a componentSnapshotEnvelope (version 1).
func (db *DB) buildComponentSnapshotForGear(ctx context.Context, gearID string) (json.RawMessage, error) {
	components, err := db.listComponents(ctx, gearID)
	if err != nil {
		return nil, fmt.Errorf("build component snapshot: %w", err)
	}
	items := make([]componentSnapshotV1, 0, len(components))
	for _, c := range components {
		var attrsRaw json.RawMessage
		if len(c.Attributes) > 0 {
			b, err := json.Marshal(c.Attributes)
			if err != nil {
				return nil, fmt.Errorf("build component snapshot marshal attrs: %w", err)
			}
			attrsRaw = b
		}
		items = append(items, componentSnapshotV1{
			ID:                c.ID,
			Name:              c.Name,
			Type:              c.Type,
			TypeKey:           c.TypeKey,
			SlotKey:           c.SlotKey,
			Brand:             c.Brand,
			Model:             c.Model,
			Attributes:        attrsRaw,
			PresetGearTypeKey: c.PresetGearTypeKey,
			InstalledAt:       c.InstalledAt,
			RemovedAt:         c.RemovedAt,
			Status:            c.Status,
		})
	}
	envelope := componentSnapshotEnvelope{
		Version:    1,
		CapturedAt: time.Now().UTC().Format(time.RFC3339),
		Components: items,
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("build component snapshot marshal envelope: %w", err)
	}
	return raw, nil
}

func (db *DB) ListBikeSetups(ctx context.Context, gearID string) ([]model.BikeSetup, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT `+bikeSetupCols+` FROM bike_setups WHERE gear_id = $1 ORDER BY is_active DESC, name`, gearID,
	)
	if err != nil {
		return nil, fmt.Errorf("list bike setups: %w", err)
	}
	return scanList(rows, scanBikeSetupRow, "bike setup", "bike setups")
}

func (db *DB) CreateBikeSetup(ctx context.Context, gearID string, create *model.BikeSetupCreate) (*model.BikeSetup, error) {
	var snapshot json.RawMessage
	if create.CaptureComponents {
		var err error
		snapshot, err = db.buildComponentSnapshotForGear(ctx, gearID)
		if err != nil {
			return nil, fmt.Errorf("create bike setup: capture snapshot: %w", err)
		}
	}
	s, err := scanBikeSetup(db.Pool.QueryRow(ctx,
		`INSERT INTO bike_setups (gear_id, name, rider_weight_kg, intended_use, notes,
		  suspension_front, suspension_rear, tires, contact_points, brakes, drivetrain,
		  is_active, component_snapshot)
		 SELECT id, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
		 FROM gear WHERE id=$1 AND `+workshop.NotConvertedSQL+` FOR SHARE
		 RETURNING `+bikeSetupCols,
		gearID, create.Name, create.RiderWeightKg, create.IntendedUse, create.Notes,
		create.SuspensionFront, create.SuspensionRear, create.Tires,
		create.ContactPoints, create.Brakes, create.Drivetrain, create.IsActive,
		snapshot,
	))
	if err != nil {
		return nil, fmt.Errorf("create bike setup: %w", err)
	}
	if s == nil {
		return nil, ErrGearNotFound
	}
	return s, nil
}

func (db *DB) UpdateBikeSetup(ctx context.Context, id string, update *model.BikeSetupUpdate) (*model.BikeSetup, error) {
	b := newSetBuilder(1)

	if update.Name != nil {
		b.Set("name", *update.Name)
	}
	if update.RiderWeightKg != nil {
		b.Set("rider_weight_kg", *update.RiderWeightKg)
	}
	if update.IntendedUse != nil {
		b.Set("intended_use", *update.IntendedUse)
	}
	if update.Notes != nil {
		b.Set("notes", *update.Notes)
	}
	if update.SuspensionFront != nil {
		b.Set("suspension_front", update.SuspensionFront)
	}
	if update.SuspensionRear != nil {
		b.Set("suspension_rear", update.SuspensionRear)
	}
	if update.Tires != nil {
		b.Set("tires", update.Tires)
	}
	if update.ContactPoints != nil {
		b.Set("contact_points", update.ContactPoints)
	}
	if update.Brakes != nil {
		b.Set("brakes", update.Brakes)
	}
	if update.Drivetrain != nil {
		b.Set("drivetrain", update.Drivetrain)
	}
	if update.IsActive != nil {
		b.Set("is_active", *update.IsActive)
	}

	// CaptureComponents three-state:
	//   nil  → leave component_snapshot unchanged (no-op)
	//   true → rebuild snapshot from current gear_components
	//   false → clear snapshot (set to NULL)
	if update.CaptureComponents != nil {
		if *update.CaptureComponents {
			// Fetch gear_id so we can look up components.
			var gearID string
			if err := db.Pool.QueryRow(ctx,
				`SELECT gear_id FROM bike_setups WHERE id = $1`, id,
			).Scan(&gearID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, nil
				}
				return nil, fmt.Errorf("update bike setup: fetch gear_id for snapshot: %w", err)
			}
			snapshot, err := db.buildComponentSnapshotForGear(ctx, gearID)
			if err != nil {
				return nil, fmt.Errorf("update bike setup: capture snapshot: %w", err)
			}
			b.Set("component_snapshot", snapshot)
		} else {
			b.Set("component_snapshot", nil)
		}
	}

	if !b.HasSets() {
		s, err := scanBikeSetup(db.Pool.QueryRow(ctx,
			`SELECT `+bikeSetupCols+` FROM bike_setups WHERE id = $1`, id,
		))
		if err != nil {
			return nil, fmt.Errorf("get bike setup: %w", err)
		}
		return s, nil
	}

	args := append(b.Args(), id)
	query := fmt.Sprintf(
		`UPDATE bike_setups SET %s WHERE id = $%d RETURNING `+bikeSetupCols,
		b.Clause(), b.NextIdx(),
	)

	s, err := scanBikeSetup(db.Pool.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, fmt.Errorf("update bike setup: %w", err)
	}
	return s, nil
}

func (db *DB) DeleteBikeSetup(ctx context.Context, id string) error {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM bike_setups WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete bike setup: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBikeSetupNotFound
	}
	return nil
}

func (db *DB) ActivateBikeSetup(ctx context.Context, id string) (*model.BikeSetup, error) {
	s, err := scanBikeSetup(db.Pool.QueryRow(ctx,
		`UPDATE bike_setups SET is_active = true
		 WHERE id = $1 RETURNING `+bikeSetupCols, id,
	))
	if err != nil {
		return nil, fmt.Errorf("activate bike setup: %w", err)
	}
	return s, nil
}

// VerifyBikeSetupOwnership returns nil if the bike setup's gear belongs to the user.
func (db *DB) VerifyBikeSetupOwnership(ctx context.Context, setupID, userID string) error {
	var id string
	return db.Pool.QueryRow(ctx,
		`SELECT bs.id FROM bike_setups bs JOIN gear g ON bs.gear_id = g.id
		 WHERE bs.id = $1 AND g.user_id = $2`, setupID, userID,
	).Scan(&id)
}
