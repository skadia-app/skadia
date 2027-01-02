package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

const gearSelectCols = `id, user_id, name, type, scope, sub_type, brand, model,
	total_distance_m, total_time_s, total_moving_time_s,
	total_elevation_gain_m, total_elevation_loss_m, total_activities,
	purchased_at, retired_at, is_retired, status, applicable_sport_predicates, notes, created_at,
	attributes, modifiers, coalesce(currency, ''), weight_g`

func scanGear(row pgx.Row) (*model.Gear, error) {
	return scanOptionalRow(row, scanGearRow)
}

func scanGearRow(g *model.Gear, row pgx.Row) error {
	return scanGearColumns(g, row)
}

// scanGearColumns reads gearSelectCols and the columns selected after them.
func scanGearColumns(g *model.Gear, row pgx.Row, more ...any) error {
	// Decode binary dates before formatting them for the API.
	var purchasedAt, retiredAt pgtype.Date
	var predicateJSON, attributesJSON, modifiersJSON []byte
	err := row.Scan(append([]any{
		&g.ID, &g.UserID, &g.Name, &g.Type, &g.Scope, &g.SubType, &g.Brand, &g.Model,
		&g.TotalDistanceM, &g.TotalTimeS, &g.TotalMovingTimeS,
		&g.TotalElevationGainM, &g.TotalElevationLossM, &g.TotalActivities,
		&purchasedAt, &retiredAt, &g.IsRetired, &g.Status, &predicateJSON, &g.Notes, &g.CreatedAt,
		&attributesJSON, &modifiersJSON, &g.Currency, &g.WeightG,
	}, more...)...)
	if err != nil {
		return err
	}
	if purchasedAt.Valid {
		s := purchasedAt.Time.Format("2006-01-02")
		g.PurchasedAt = &s
	}
	if retiredAt.Valid {
		s := retiredAt.Time.Format("2006-01-02")
		g.RetiredAt = &s
	}
	if len(predicateJSON) > 0 {
		if err := json.Unmarshal(predicateJSON, &g.ApplicableSportPredicates); err != nil {
			return fmt.Errorf("scan gear applicable_sport_predicates: %w", err)
		}
	}
	if g.ApplicableSportPredicates == nil {
		g.ApplicableSportPredicates = []gearpkg.GearDefaultPredicate{}
	}
	// Keep legacy field in sync for backward compatibility.
	g.DefaultSportPredicates = g.ApplicableSportPredicates
	if len(attributesJSON) > 0 && string(attributesJSON) != "{}" {
		if err := json.Unmarshal(attributesJSON, &g.Attributes); err != nil {
			return fmt.Errorf("scan gear attributes: %w", err)
		}
	}
	if g.Attributes == nil {
		g.Attributes = map[string]any{}
	}
	if len(modifiersJSON) > 0 && string(modifiersJSON) != "{}" {
		if err := json.Unmarshal(modifiersJSON, &g.Modifiers); err != nil {
			return fmt.Errorf("scan gear modifiers: %w", err)
		}
	}
	if g.Modifiers == nil {
		g.Modifiers = map[string]any{}
	}
	g.EffectiveSportPredicates = gearpkg.EffectiveSportPredicates(g.ApplicableSportPredicates, g.Type, g.Modifiers)
	return nil
}

func (db *DB) ListGear(ctx context.Context, userID string, status string) ([]model.Gear, error) {
	var rows pgx.Rows
	var err error
	if status != "" {
		rows, err = db.Pool.Query(ctx,
			`SELECT `+gearSelectCols+` FROM gear WHERE user_id = $1 AND `+workshop.NotConvertedSQL+` AND status = $2 ORDER BY name`,
			userID, status)
	} else {
		rows, err = db.Pool.Query(ctx,
			`SELECT `+gearSelectCols+` FROM gear WHERE user_id = $1 AND `+workshop.NotConvertedSQL+` ORDER BY name`,
			userID)
	}
	if err != nil {
		return nil, fmt.Errorf("list gear: %w", err)
	}
	return scanList(rows, scanGearRow, "gear", "gear")
}

// An explicit empty list clears the predicates even when the legacy field
// is populated. Updates skip this step entirely when both fields are absent.
func marshalGearPredicates(applicable, legacy *[]gearpkg.GearDefaultPredicate) ([]byte, error) {
	var raw []gearpkg.GearDefaultPredicate
	if applicable != nil {
		raw = *applicable
	} else if legacy != nil {
		raw = *legacy
	}
	predicates, err := gearpkg.NormalizeGearDefaultPredicates(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(predicates)
}

func (db *DB) CreateGear(ctx context.Context, userID string, create *model.GearCreate) (*model.Gear, error) {
	return translateWorkshop(ctx, db, userID, func() (*model.Gear, error) {
		return db.createLegacyGear(ctx, userID, create)
	}, func() (*model.Gear, error) {
		return db.createGearDerived(ctx, userID, create)
	})
}

func (db *DB) createLegacyGear(ctx context.Context, userID string, create *model.GearCreate) (*model.Gear, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create gear: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	g, err := db.CreateGearTx(ctx, tx, userID, create)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create gear: commit: %w", err)
	}
	return g, nil
}

func (db *DB) CreateGearTx(ctx context.Context, tx pgx.Tx, userID string, create *model.GearCreate) (*model.Gear, error) {
	predicateJSON, err := marshalGearPredicates(create.ApplicableSportPredicates, create.DefaultSportPredicates)
	if err != nil {
		return nil, fmt.Errorf("create gear: %w", err)
	}

	// Derive scope from type key via schema; unknown types default to "other".
	scope := create.Scope
	if scope == "" {
		if gt, ok := gearpkg.LookupGearType(create.Type); ok {
			scope = gt.Scope
		}
		if scope == "" {
			scope = "other"
		}
	}

	attrs := create.Attributes
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		return nil, fmt.Errorf("create gear: marshal attributes: %w", err)
	}
	mods := create.Modifiers
	if mods == nil {
		mods = map[string]any{}
	}
	modsJSON, err := json.Marshal(mods)
	if err != nil {
		return nil, fmt.Errorf("create gear: marshal modifiers: %w", err)
	}

	g, err := scanGear(tx.QueryRow(ctx,
		`INSERT INTO gear (user_id, name, type, scope, sub_type, brand, model, purchased_at,
		                   applicable_sport_predicates, notes, attributes, modifiers, id, currency)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11::jsonb, $12::jsonb,
		         COALESCE(NULLIF($13, '')::uuid, gen_random_uuid()),
		         (SELECT currency FROM users WHERE id = $1))
		 RETURNING `+gearSelectCols,
		userID, create.Name, create.Type, scope, create.SubType, create.Brand, create.Model,
		create.PurchasedAt, string(predicateJSON), create.Notes,
		string(attrsJSON), string(modsJSON), create.ID,
	))
	if err != nil {
		return nil, fmt.Errorf("create gear: %w", err)
	}

	// Strip client-supplied IDs on create — they'd never collide with anything
	// that exists yet, but accepting them is a foot-gun for callers that copy
	// payloads between gear items.
	if len(create.Components) > 0 {
		clean := make([]model.GearComponentInput, len(create.Components))
		for i, c := range create.Components {
			c.ID = ""
			clean[i] = c
		}
		if err := db.ApplyGearComponents(ctx, tx, g.ID, userID, clean); err != nil {
			return nil, fmt.Errorf("create gear: apply components: %w", err)
		}
	}

	return gearWithComponents(ctx, tx, g)
}

func gearWithComponents(ctx context.Context, q Querier, g *model.Gear) (*model.Gear, error) {
	components, err := listComponentsOn(ctx, q, g.ID)
	if err != nil {
		return nil, err
	}
	g.Components = components
	return g, nil
}

func (db *DB) GetGear(ctx context.Context, id string) (*model.Gear, error) {
	g, err := scanGear(db.Pool.QueryRow(ctx,
		`SELECT `+gearSelectCols+` FROM gear WHERE id = $1 AND `+workshop.NotConvertedSQL, id,
	))
	if err != nil {
		return nil, fmt.Errorf("get gear: %w", err)
	}
	if g == nil {
		return nil, nil
	}

	return gearWithComponents(ctx, db.Pool, g)
}

// UpdateGear changes the stated details of a gear item. It returns nil for
// an unknown one. A switched account records the change in the workshop
// journal; a proposal awaiting review has no entries there yet.
func (db *DB) UpdateGear(ctx context.Context, id string, update *model.GearUpdate) (*model.Gear, error) {
	var owner, review string
	err := db.Pool.QueryRow(ctx, `SELECT user_id::text,review_status FROM gear WHERE id=$1 AND `+workshop.NotConvertedSQL, id).Scan(&owner, &review)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update gear: %w", err)
	}
	legacy := func() (*model.Gear, error) { return db.updateLegacyGear(ctx, id, update) }
	if !workshop.Confirmed(review) {
		return legacy()
	}
	return translateWorkshop(ctx, db, owner, legacy, func() (*model.Gear, error) {
		return db.updateGearDerived(ctx, owner, id, update)
	})
}

func (db *DB) updateLegacyGear(ctx context.Context, id string, update *model.GearUpdate) (*model.Gear, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("update gear: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	g, err := db.UpdateGearTx(ctx, tx, id, update)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("update gear: commit: %w", err)
	}
	return g, nil
}

// UpdateGearTx is UpdateGear in the caller's transaction, for accounts
// without a workshop journal and for proposals.
func (db *DB) UpdateGearTx(ctx context.Context, tx pgx.Tx, id string, update *model.GearUpdate) (*model.Gear, error) {
	b, err := gearUpdateFields(update)
	if err != nil {
		return nil, err
	}
	var g *model.Gear
	if b.HasSets() {
		args := append(b.Args(), id)
		query := fmt.Sprintf(
			`UPDATE gear SET %s WHERE id = $%d AND `+workshop.NotConvertedSQL+` RETURNING `+gearSelectCols,
			b.Clause(), b.NextIdx(),
		)
		g, err = scanGear(tx.QueryRow(ctx, query, args...))
		if err != nil {
			return nil, fmt.Errorf("update gear: %w", err)
		}
	} else {
		// No top-level fields changed — just look up the row inside the tx so
		// downstream component-apply still has a consistent owner snapshot.
		g, err = scanGear(tx.QueryRow(ctx,
			`SELECT `+gearSelectCols+` FROM gear WHERE id = $1 AND `+workshop.NotConvertedSQL, id,
		))
		if err != nil {
			return nil, fmt.Errorf("update gear: lookup: %w", err)
		}
	}
	if g == nil {
		return nil, nil
	}

	if update.Components != nil {
		if err := db.ApplyGearComponents(ctx, tx, id, g.UserID, *update.Components); err != nil {
			return nil, fmt.Errorf("update gear: apply components: %w", err)
		}
	}

	return gearWithComponents(ctx, tx, g)
}

func gearUpdateFields(update *model.GearUpdate) (*setBuilder, error) {
	b := newSetBuilder(1)
	// Conditions on the stored row that hold when this update changes how the
	// gear is classified, not when a form sends the same values again.
	var reclassified []string

	if update.Name != nil {
		b.Set("name", *update.Name)
	}
	if update.Type != nil {
		reclassified = append(reclassified, fmt.Sprintf("type IS DISTINCT FROM $%d", b.NextIdx()))
		b.Set("type", *update.Type)
	}
	if update.SubType != nil {
		b.Set("sub_type", *update.SubType)
	}
	if update.Brand != nil {
		b.Set("brand", *update.Brand)
	}
	if update.Model != nil {
		b.Set("model", *update.Model)
	}
	if update.PurchasedAt != nil {
		b.Set("purchased_at", *update.PurchasedAt)
	}
	if update.RetiredAt != nil {
		b.Set("retired_at", *update.RetiredAt)
	}
	if update.IsRetired != nil {
		b.Set("is_retired", *update.IsRetired)
	}
	if update.ApplicableSportPredicates != nil || update.DefaultSportPredicates != nil {
		predicateJSON, err := marshalGearPredicates(update.ApplicableSportPredicates, update.DefaultSportPredicates)
		if err != nil {
			return nil, fmt.Errorf("update gear: %w", err)
		}
		idx := b.NextIdx()
		b.SetExpr(fmt.Sprintf("applicable_sport_predicates = $%d::jsonb", idx), string(predicateJSON))
		b.idx++
	}
	if update.Attributes != nil {
		attrsJSON, err := json.Marshal(update.Attributes)
		if err != nil {
			return nil, fmt.Errorf("update gear: marshal attributes: %w", err)
		}
		idx := b.NextIdx()
		b.SetExpr(fmt.Sprintf("attributes = $%d::jsonb", idx), string(attrsJSON))
		b.idx++
	}
	if update.Modifiers != nil {
		modsJSON, err := json.Marshal(update.Modifiers)
		if err != nil {
			return nil, fmt.Errorf("update gear: marshal modifiers: %w", err)
		}
		idx := b.NextIdx()
		b.SetExpr(fmt.Sprintf("modifiers = $%d::jsonb", idx), string(modsJSON))
		reclassified = append(reclassified, fmt.Sprintf("modifiers IS DISTINCT FROM $%d::jsonb", idx))
		b.idx++
	}
	if update.Scope != nil {
		reclassified = append(reclassified, fmt.Sprintf("scope IS DISTINCT FROM $%d", b.NextIdx()))
		b.Set("scope", *update.Scope)
	}
	if update.Notes != nil {
		b.Set("notes", *update.Notes)
	}
	if update.WeightG != nil {
		b.Set("weight_g", *update.WeightG)
	}
	if len(reclassified) > 0 {
		b.SetExpr("garmin_type_settled = " + garminTypeSettledSQL(strings.Join(reclassified, " OR ")))
	}
	return b, nil
}

// DeleteGear returns the files of the deleted photos as cleanup candidates.
// Photos show the equipment and go with it. Every other document belongs to
// the account and only loses its link (gear_documents.gear_id is SET NULL).
// An account without the workshop loses the parts of the gear with it. A
// switched account keeps the history of gear in use: the gear is retired with
// its photos and parts. Rejecting a proposal still deletes it.
func (db *DB) DeleteGear(ctx context.Context, userID, gearID string) ([]string, error) {
	var review string
	err := db.Pool.QueryRow(ctx, `SELECT review_status FROM gear WHERE id=$1 AND user_id=$2 AND `+workshop.NotConvertedSQL, gearID, userID).Scan(&review)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGearNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("delete gear: %w", err)
	}
	legacy := func() ([]string, error) { return db.deleteLegacyGear(ctx, userID, gearID) }
	if !workshop.Confirmed(review) {
		return legacy()
	}
	return translateWorkshop(ctx, db, userID, legacy, func() ([]string, error) {
		return nil, db.RecordGearStatus(ctx, userID, gearID, workshop.StatusRetired, "")
	})
}

func (db *DB) deleteLegacyGear(ctx context.Context, userID, gearID string) ([]string, error) {
	var files []string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Lock first, so no photo can be attached between both deletions.
		var locked bool
		err := tx.QueryRow(ctx, `SELECT true FROM gear WHERE id=$1 AND user_id=$2 AND `+workshop.NotConvertedSQL+` FOR UPDATE`,
			gearID, userID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrGearNotFound
		}
		if err != nil {
			return fmt.Errorf("lock gear: %w", err)
		}
		if files, err = deleteSubjectPhotos(ctx, tx, userID, `gear_id=$2`, gearID); err != nil {
			return err
		}
		partFiles, err := deleteLegacyGearPartsTx(ctx, tx, userID, gearID)
		if err != nil {
			return err
		}
		files = append(files, partFiles...)
		if _, err := tx.Exec(ctx, `DELETE FROM gear WHERE id=$1 AND user_id=$2`, gearID, userID); err != nil {
			return fmt.Errorf("delete gear: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// UpdateGearStatus changes the status of a gear item (active, stored, retired).
// userID is required to prevent cross-user updates (defense-in-depth; caller also checks ownership).
// A switched account records the change in the workshop journal.
func (db *DB) UpdateGearStatus(ctx context.Context, id, userID, status string) error {
	return translateWorkshopWrite(ctx, db, userID, func() error {
		return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			return db.UpdateGearStatusTx(ctx, tx, id, userID, status)
		})
	}, func() error {
		return db.RecordGearStatus(ctx, userID, id, status, "")
	})
}

func (db *DB) UpdateGearStatusTx(ctx context.Context, tx pgx.Tx, id, userID, status string) error {
	isRetired := status == "retired"
	tag, err := tx.Exec(ctx,
		`UPDATE gear SET status = $1, is_retired = $2 WHERE id = $3 AND user_id = $4 AND `+workshop.NotConvertedSQL,
		status, isRetired, id, userID,
	)
	if err != nil {
		return fmt.Errorf("update gear status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrGearNotFound
	}
	return nil
}

// A converted row is kept for historical references only. The equipment
// APIs cannot use it as an owned gear item, even for an earlier date.
func (db *DB) VerifyGearOwnership(ctx context.Context, gearID, userID string) error {
	var id string
	return db.Pool.QueryRow(ctx,
		`SELECT id FROM gear WHERE id = $1 AND user_id = $2 AND `+workshop.NotConvertedSQL, gearID, userID,
	).Scan(&id)
}

func (db *DB) GearOwnedBy(ctx context.Context, gearID, userID string) (bool, error) {
	return GearOwnedByOn(ctx, db.Pool, gearID, userID)
}

func GearOwnedByOn(ctx context.Context, q Querier, gearID, userID string) (bool, error) {
	if strings.TrimSpace(userID) == "" {
		return false, fmt.Errorf("userID must not be empty")
	}
	var owned bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM gear WHERE id = $1 AND user_id = $2 AND `+workshop.NotConvertedSQL+`)`,
		gearID, userID,
	).Scan(&owned); err != nil {
		return false, err
	}
	return owned, nil
}

// GearNameCandidate is a slim gear row returned for name-ambiguity resolution.
type GearNameCandidate struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	PurchasedAt *string `json:"purchased_at,omitempty"`
}

// FindGearByName returns 0 candidates (no match), 1 candidate (unique match),
// or >1 candidates (ambiguous) for the given name within a user's gear.
func (db *DB) FindGearByName(ctx context.Context, userID, name string) ([]GearNameCandidate, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, name, type, purchased_at
		 FROM gear
		 WHERE user_id = $1 AND name = $2 AND `+workshop.NotConvertedSQL+`
		 ORDER BY created_at`,
		userID, name,
	)
	if err != nil {
		return nil, fmt.Errorf("find gear by name: %w", err)
	}
	defer rows.Close()

	var candidates []GearNameCandidate
	for rows.Next() {
		var c GearNameCandidate
		var purchasedAt pgtype.Date
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &purchasedAt); err != nil {
			return nil, fmt.Errorf("scan gear name candidate: %w", err)
		}
		if purchasedAt.Valid {
			s := purchasedAt.Time.Format("2006-01-02")
			c.PurchasedAt = &s
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find gear by name: %w", err)
	}
	return candidates, nil
}
