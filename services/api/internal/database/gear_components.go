package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// componentSelectCols are the columns returned by component queries.
// Includes the 000355 columns: type_key, slot_key, preset_gear_type_key,
// attributes, plus descent / moving-time / activities totals.
const componentSelectCols = `id, part_number, COALESCE(gear_id::text, ''), parent_component_id, name, type, type_key, slot_key,
	preset_gear_type_key,
	brand, model,
	total_distance_m, total_elevation_gain_m, total_elevation_loss_m,
	total_time_s, total_moving_time_s, total_activities,
	attributes,
	purchase_price, purchase_date, weight_g, serial_number,
	installed_at, removed_at, is_retired, status, notes`

// ErrInvalidPurchaseDate reports a component purchase date that is not a finite
// calendar date in YYYY-MM-DD form.
var ErrInvalidPurchaseDate = errors.New("purchase date must be a calendar date (YYYY-MM-DD)")

// ValidatePurchaseDate accepts nil and finite calendar dates. Values such as
// "infinity" or "-infinity" are accepted by the database date type but cannot
// be represented as a calendar date.
func ValidatePurchaseDate(v *string) error {
	if v == nil {
		return nil
	}
	d, err := time.Parse(time.DateOnly, *v)
	if err != nil || d.Year() < 1 {
		return ErrInvalidPurchaseDate
	}
	return nil
}

// scanComponentRow scans the columns listed in componentSelectCols (in order)
// into c. attributesJSON is unmarshaled into c.Attributes. ErrNoRows is
// surfaced to the caller so it can decide whether absent rows are an error.
func scanComponentRow(c *model.GearComponent, row pgx.Row) error {
	var attributesJSON []byte
	var purchased pgtype.Date
	var installed, removed pgtype.Timestamptz
	err := row.Scan(
		&c.ID, &c.PartNumber, &c.GearID, &c.ParentComponentID, &c.Name, &c.Type,
		&c.TypeKey, &c.SlotKey, &c.PresetGearTypeKey, &c.Brand, &c.Model,
		&c.TotalDistanceM, &c.TotalElevationGainM, &c.TotalElevationLossM,
		&c.TotalTimeS, &c.TotalMovingTimeS, &c.TotalActivities,
		&attributesJSON,
		&c.PurchasePrice, &purchased, &c.WeightG, &c.SerialNumber,
		&installed, &removed, &c.IsRetired, &c.Status, &c.Notes,
	)
	if err != nil {
		return err
	}
	// Stored infinite values have no calendar representation and read as unknown.
	if purchased.Valid && purchased.InfinityModifier == pgtype.Finite {
		c.PurchaseDate = new(purchased.Time.Format(time.DateOnly))
	}
	if installed.Valid && installed.InfinityModifier == pgtype.Finite {
		c.InstalledAt = new(installed.Time.UTC().Format(time.RFC3339Nano))
	}
	if removed.Valid && removed.InfinityModifier == pgtype.Finite {
		c.RemovedAt = new(removed.Time.UTC().Format(time.RFC3339Nano))
	}
	if len(attributesJSON) > 0 && string(attributesJSON) != "{}" {
		if err := json.Unmarshal(attributesJSON, &c.Attributes); err != nil {
			return fmt.Errorf("scan component attributes: %w", err)
		}
	}
	if c.Attributes == nil {
		c.Attributes = map[string]any{}
	}
	return nil
}

// scanComponent scans a component row into a model.GearComponent.
// Returns (nil, nil) when the row is absent (pgx.ErrNoRows).
func scanComponent(row pgx.Row) (*model.GearComponent, error) {
	return scanOptionalRow(row, scanComponentRow)
}

func (db *DB) listComponents(ctx context.Context, gearID string) ([]model.GearComponent, error) {
	return listComponentsOn(ctx, db.Pool, gearID)
}

func listComponentsOn(ctx context.Context, q Querier, gearID string) ([]model.GearComponent, error) {
	rows, err := q.Query(ctx,
		`SELECT `+componentSelectCols+` FROM gear_components WHERE gear_id = $1 ORDER BY name`, gearID,
	)
	if err != nil {
		return nil, fmt.Errorf("list components: %w", err)
	}
	// Component lists label the entire row, including attribute decoding errors.
	return collectList(rows, "components", func(c *model.GearComponent) error {
		if err := scanComponentRow(c, rows); err != nil {
			return fmt.Errorf("scan component: %w", err)
		}
		return nil
	})
}

func (db *DB) CreateComponent(ctx context.Context, gearID string, create *model.GearComponentCreate) (*model.GearComponent, error) {
	if err := ValidatePurchaseDate(create.PurchaseDate); err != nil {
		return nil, err
	}
	var owner string
	err := db.Pool.QueryRow(ctx, `SELECT user_id::text FROM gear WHERE id=$1 AND `+workshop.NotConvertedSQL, gearID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGearNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("create component: %w", err)
	}
	return translateWorkshop(ctx, db, owner, func() (*model.GearComponent, error) {
		return CreateComponentTx(ctx, db.Pool, gearID, create)
	}, func() (*model.GearComponent, error) {
		return db.createComponentDerived(ctx, owner, gearID, create)
	})
}

// requireParentComponent checks that a component's parent belongs to the owner
// of gearID and is not the component itself (componentID, empty for a new one).
// It may sit on another item, because moving a component to other gear keeps
// its parent.
func requireParentComponent(ctx context.Context, q Querier, gearID, componentID string, parentID *string) error {
	if parentID == nil {
		return nil
	}
	if !model.IsCanonicalUUID(*parentID) || strings.EqualFold(*parentID, componentID) {
		return ErrParentComponentNotFound
	}
	var owned bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM gear_components p
			  JOIN gear g ON g.user_id = p.user_id
			 WHERE p.id = $1 AND g.id = $2)`, *parentID, gearID).Scan(&owned); err != nil {
		return fmt.Errorf("check parent component: %w", err)
	}
	if !owned {
		return ErrParentComponentNotFound
	}
	return nil
}

// componentWriteError reports a parent deleted since requireParentComponent
// like one that was missing from the start.
func componentWriteError(err error) error {
	if isForeignKeyViolation(err, "gear_components_parent_component_id_fkey") {
		return ErrParentComponentNotFound
	}
	return err
}

// CreateComponentTx adds a component to gearID on an account without a workshop
// journal. Callers verify that the gear belongs to the user.
func CreateComponentTx(ctx context.Context, q Querier, gearID string, create *model.GearComponentCreate) (*model.GearComponent, error) {
	if err := requireParentComponent(ctx, q, gearID, "", create.ParentComponentID); err != nil {
		return nil, err
	}
	c, err := scanComponent(q.QueryRow(ctx,
		`INSERT INTO gear_components (gear_id, parent_component_id, name, type, brand, model,
		  purchase_price, purchase_date, weight_g, serial_number, notes, preset_gear_type_key, id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($12, ''), COALESCE(NULLIF($13, '')::uuid, gen_random_uuid()))
		 RETURNING `+componentSelectCols,
		gearID, create.ParentComponentID, create.Name, create.Type, create.Brand, create.Model,
		create.PurchasePrice, create.PurchaseDate, create.WeightG, create.SerialNumber, create.Notes,
		create.PresetGearTypeKey, create.ID,
	))
	if err != nil {
		return nil, fmt.Errorf("create component: %w", componentWriteError(err))
	}
	return c, nil
}

// ApplyGearComponents reconciles the gear_components rows belonging to a gear
// item with the desired list. The gear/userID pair is verified explicitly on
// every UPDATE/DELETE so a malicious payload cannot edit another user's
// components by sending a foreign id.
//
// Diff semantics:
//   - row in DB but not in desired (matched by id) → DELETE
//   - row in desired with empty/zero id            → INSERT
//   - row in both                                  → UPDATE the editable fields
//
// Server-only analytics columns (totals, activity counts) and timestamps are
// never written from the client.
func (db *DB) ApplyGearComponents(ctx context.Context, tx pgx.Tx, gearID, userID string, desired []model.GearComponentInput) error {
	for i := range desired {
		if err := ValidatePurchaseDate(desired[i].PurchaseDate); err != nil {
			return err
		}
	}
	// Defense-in-depth: confirm the gear belongs to userID before any write.
	var ownerID string
	if err := tx.QueryRow(ctx,
		`SELECT user_id FROM gear WHERE id = $1`, gearID,
	).Scan(&ownerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrGearNotFound
		}
		return fmt.Errorf("apply components: lookup gear owner: %w", err)
	}
	if ownerID != userID {
		return ErrGearNotFound
	}
	if err := RequireLegacyWorkshopTx(ctx, tx, userID); err != nil {
		return err
	}

	existingRows, err := tx.Query(ctx,
		`SELECT id FROM gear_components WHERE gear_id = $1`, gearID,
	)
	if err != nil {
		return fmt.Errorf("apply components: list existing: %w", err)
	}
	existingIDs := map[string]struct{}{}
	for existingRows.Next() {
		var id string
		if err := existingRows.Scan(&id); err != nil {
			existingRows.Close()
			return fmt.Errorf("apply components: scan id: %w", err)
		}
		existingIDs[id] = struct{}{}
	}
	existingRows.Close()
	if err := existingRows.Err(); err != nil {
		return fmt.Errorf("apply components: iterate existing: %w", err)
	}

	desiredIDs := map[string]struct{}{}
	for _, item := range desired {
		if item.ID != "" {
			desiredIDs[item.ID] = struct{}{}
		}
	}

	// Phase 1: delete rows present in DB but not in desired.
	// Constrained to gear_id so a forged id cannot reach another gear.
	for id := range existingIDs {
		if _, keep := desiredIDs[id]; keep {
			continue
		}
		tag, err := tx.Exec(ctx,
			`DELETE FROM gear_components WHERE id = $1 AND gear_id = $2`,
			id, gearID,
		)
		if err != nil {
			return fmt.Errorf("apply components: delete %s: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("apply components: delete %s: row vanished mid-tx", id)
		}
	}

	// Phase 2: upsert each desired row.
	for _, item := range desired {
		if err := requireParentComponent(ctx, tx, gearID, item.ID, item.ParentComponentID); err != nil {
			return fmt.Errorf("apply components: %w", err)
		}
		attrs := item.Attributes
		if attrs == nil {
			attrs = map[string]any{}
		}
		attrsJSON, err := json.Marshal(attrs)
		if err != nil {
			return fmt.Errorf("apply components: marshal attributes: %w", err)
		}

		isRetired := false
		if item.IsRetired != nil {
			isRetired = *item.IsRetired
		}

		if item.ID == "" {
			// INSERT — id is generated server-side.
			if _, err := tx.Exec(ctx,
				`INSERT INTO gear_components (gear_id, parent_component_id, name, type, type_key, slot_key,
				   preset_gear_type_key,
				   brand, model, purchase_price, purchase_date, weight_g, serial_number,
				   is_retired, notes, attributes)
				 VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb)`,
				gearID, item.ParentComponentID, item.Name, item.Type, item.TypeKey, item.SlotKey,
				item.PresetGearTypeKey,
				item.Brand, item.Model, item.PurchasePrice, item.PurchaseDate, item.WeightG, item.SerialNumber,
				isRetired, item.Notes, string(attrsJSON),
			); err != nil {
				return fmt.Errorf("apply components: insert: %w", componentWriteError(err))
			}
			continue
		}

		// UPDATE — gear_id is also in the WHERE so a forged id pointing at
		// another gear (and thus another user's data) cannot be touched.
		if _, ok := existingIDs[item.ID]; !ok {
			return fmt.Errorf("apply components: %w: %s on gear %s", ErrComponentNotFound, item.ID, gearID)
		}
		tag, err := tx.Exec(ctx,
			`UPDATE gear_components
			    SET parent_component_id   = $1,
			        name                  = $2,
			        type                  = $3,
			        type_key              = $4,
			        slot_key              = $5,
			        preset_gear_type_key  = NULLIF($6, ''),
			        brand                 = $7,
			        model                 = $8,
			        purchase_price        = $9,
			        purchase_date         = $10,
			        weight_g              = $11,
			        serial_number         = $12,
			        is_retired            = $13,
			        notes                 = $14,
			        attributes            = $15::jsonb
			  WHERE id = $16 AND gear_id = $17`,
			item.ParentComponentID, item.Name, item.Type, item.TypeKey, item.SlotKey,
			item.PresetGearTypeKey,
			item.Brand, item.Model, item.PurchasePrice, item.PurchaseDate, item.WeightG, item.SerialNumber,
			isRetired, item.Notes, string(attrsJSON),
			item.ID, gearID,
		)
		if err != nil {
			return fmt.Errorf("apply components: update %s: %w", item.ID, componentWriteError(err))
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("apply components: update %s: id not on gear %s", item.ID, gearID)
		}
	}

	return nil
}

// UpdateComponent changes the stated details of a part. It returns nil for an
// unknown one. A switched account records the change in the workshop journal;
// a proposal awaiting review has no entries there yet. nil pointers leave the
// detail unchanged. presetGearTypeKey supports clearing the
// preset back to NULL by passing a pointer to the empty string.
func (db *DB) UpdateComponent(ctx context.Context, id string, name, typ *string, brand, modelStr, notes *string, isRetired *bool, purchasePrice *float64, purchaseDate, serialNumber *string, weightG *int, presetGearTypeKey *string) (*model.GearComponent, error) {
	if err := ValidatePurchaseDate(purchaseDate); err != nil {
		return nil, err
	}
	fields := componentFields{name: name, typeKey: typ, brand: brand, model: modelStr, notes: notes, isRetired: isRetired,
		purchasePrice: purchasePrice, purchaseDate: purchaseDate, serialNumber: serialNumber, weightG: weightG, presetGearTypeKey: presetGearTypeKey}
	owner, proposed, err := db.componentOwner(ctx, id)
	if errors.Is(err, ErrComponentNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	legacy := func() (*model.GearComponent, error) { return db.updateLegacyComponent(ctx, id, fields) }
	if proposed {
		return legacy()
	}
	return translateWorkshop(ctx, db, owner, legacy, func() (*model.GearComponent, error) {
		return db.updateComponentDerived(ctx, owner, id, fields)
	})
}

func (db *DB) updateLegacyComponent(ctx context.Context, id string, f componentFields) (*model.GearComponent, error) {
	b := newSetBuilder(1)

	if f.name != nil {
		b.Set("name", *f.name)
	}
	if f.typeKey != nil {
		b.Set("type", *f.typeKey)
	}
	if f.brand != nil {
		b.Set("brand", *f.brand)
	}
	if f.model != nil {
		b.Set("model", *f.model)
	}
	if f.notes != nil {
		b.Set("notes", *f.notes)
	}
	if f.isRetired != nil {
		b.Set("is_retired", *f.isRetired)
	}
	if f.purchasePrice != nil {
		b.Set("purchase_price", *f.purchasePrice)
	}
	if f.purchaseDate != nil {
		b.Set("purchase_date", *f.purchaseDate)
	}
	if f.serialNumber != nil {
		b.Set("serial_number", *f.serialNumber)
	}
	if f.weightG != nil {
		b.Set("weight_g", *f.weightG)
	}
	if f.presetGearTypeKey != nil {
		// Empty string clears the preset (column allows NULL).
		if *f.presetGearTypeKey == "" {
			b.Set("preset_gear_type_key", nil)
		} else {
			b.Set("preset_gear_type_key", *f.presetGearTypeKey)
		}
	}

	if !b.HasSets() {
		// No changes, just return the existing component
		c, err := scanComponent(db.Pool.QueryRow(ctx,
			`SELECT `+componentSelectCols+` FROM gear_components WHERE id = $1`, id,
		))
		if err != nil {
			return nil, fmt.Errorf("get component: %w", err)
		}
		return c, nil
	}

	args := append(b.Args(), id)
	query := fmt.Sprintf(
		`UPDATE gear_components SET %s WHERE id = $%d RETURNING `+componentSelectCols,
		b.Clause(), b.NextIdx(),
	)

	c, err := scanComponent(db.Pool.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, fmt.Errorf("update component: %w", err)
	}
	return c, nil
}

// DeleteComponent returns the files of the deleted photos as cleanup
// candidates. Photos of the part and of its services go with it; every other
// document belongs to the account and only loses its link. A switched account
// keeps the history of a part in use: the part is retired with its photos.
// Rejecting a proposal still deletes it.
func (db *DB) DeleteComponent(ctx context.Context, userID, id string) ([]string, error) {
	owner, proposed, err := db.componentOwner(ctx, id)
	if err != nil {
		return nil, err
	}
	if owner != userID {
		return nil, ErrComponentNotFound
	}
	legacy := func() ([]string, error) { return db.deleteLegacyComponent(ctx, userID, id) }
	if proposed {
		return legacy()
	}
	return translateWorkshop(ctx, db, userID, legacy, func() ([]string, error) {
		return nil, db.deleteComponentDerived(ctx, userID, id)
	})
}

func (db *DB) deleteLegacyComponent(ctx context.Context, userID, id string) ([]string, error) {
	var files []string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var locked bool
		err := tx.QueryRow(ctx, `SELECT true FROM gear_components WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrComponentNotFound
		}
		if err != nil {
			return fmt.Errorf("lock component: %w", err)
		}
		if files, err = deleteSubjectPhotos(ctx, tx, userID,
			`(component_id=$2 OR service_event_id IN (SELECT id FROM gear_service_events WHERE component_id=$2))`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM gear_components WHERE id=$1 AND user_id=$2`, id, userID); err != nil {
			return fmt.Errorf("delete component: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// deleteLegacyGearPartsTx deletes the parts of gear that is being deleted and
// returns the files of their photos. Without the workshop a part exists only
// on its gear: nothing would show it afterwards.
func deleteLegacyGearPartsTx(ctx context.Context, tx pgx.Tx, userID, gearID string) ([]string, error) {
	if active, err := workshopActive(ctx, tx, userID); err != nil || active {
		return nil, err
	}
	const parts = `(SELECT id FROM gear_components WHERE user_id=$1 AND gear_id=$2)`
	files, err := deleteSubjectPhotos(ctx, tx, userID,
		`(component_id IN `+parts+` OR service_event_id IN (SELECT id FROM gear_service_events WHERE component_id IN `+parts+`))`, gearID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gear_components WHERE user_id=$1 AND gear_id=$2`, userID, gearID); err != nil {
		return nil, fmt.Errorf("delete parts of gear: %w", err)
	}
	return files, nil
}

func (db *DB) ListComponentPresets(ctx context.Context, gearType string) ([]model.ComponentTypePreset, error) {
	query := `SELECT id, name, category, gear_type, default_interval_type, default_interval_value,
		track_elevation, sort_order
		FROM component_type_presets`
	var args []any
	if gearType != "" {
		query += ` WHERE gear_type = $1 OR gear_type IS NULL`
		args = append(args, gearType)
	}
	query += ` ORDER BY sort_order, name`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list component presets: %w", err)
	}
	defer rows.Close()

	var items []model.ComponentTypePreset
	for rows.Next() {
		var p model.ComponentTypePreset
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Category, &p.GearType, &p.DefaultIntervalType,
			&p.DefaultIntervalValue, &p.TrackElevation, &p.SortOrder,
		); err != nil {
			return nil, fmt.Errorf("scan component preset: %w", err)
		}
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list component presets: %w", err)
	}
	if items == nil {
		items = []model.ComponentTypePreset{}
	}
	return items, nil
}

// OwnedComponent returns the name of the user's part and the equipment it is
// on, if any, or ErrComponentNotFound. An ID that is none names no part.
func OwnedComponent(ctx context.Context, q rowQuerier, componentID, userID string) (gearID, name string, err error) {
	err = q.QueryRow(ctx,
		`SELECT coalesce(gc.gear_id::text, ''), gc.name FROM gear_components gc
		 WHERE gc.id = $1 AND gc.user_id = $2`, componentID, userID,
	).Scan(&gearID, &name)
	switch {
	case errors.Is(err, pgx.ErrNoRows), isUnreadableValue(err):
		return "", "", ErrComponentNotFound
	case err != nil:
		return "", "", fmt.Errorf("read owned component: %w", err)
	}
	return gearID, name, nil
}

// VerifyComponentOwnership returns ErrComponentNotFound unless the part is the
// user's.
func (db *DB) VerifyComponentOwnership(ctx context.Context, componentID, userID string) error {
	_, _, err := OwnedComponent(ctx, db.Pool, componentID, userID)
	return err
}

// ComponentNameCandidate is a slim component row for name-ambiguity resolution.
type ComponentNameCandidate struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// FindComponentsByName returns all active components on a gear item with the given name.
func (db *DB) FindComponentsByName(ctx context.Context, gearID, name string) ([]ComponentNameCandidate, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, name, type FROM gear_components
		 WHERE gear_id = $1 AND name = $2 AND is_retired = false
		 ORDER BY id`,
		gearID, name,
	)
	if err != nil {
		return nil, fmt.Errorf("find components by name: %w", err)
	}
	defer rows.Close()

	var candidates []ComponentNameCandidate
	for rows.Next() {
		var c ComponentNameCandidate
		if err := rows.Scan(&c.ID, &c.Name, &c.Type); err != nil {
			return nil, fmt.Errorf("scan component name candidate: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find components by name: %w", err)
	}
	return candidates, nil
}
