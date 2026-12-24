package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// GarminGearState tells what the account did with gear of a Garmin export.
type GarminGearState int

const (
	GarminGearNew       GarminGearState = iota // not recorded before
	GarminGearKnown                            // recorded under this ID
	GarminGearMerged                           // recorded, then merged into other gear
	GarminGearConverted                        // became something that is not gear
)

// SetGearGarminID sets the garmin_gear_id on an existing gear item.
func (db *DB) SetGearGarminID(ctx context.Context, gearID, garminGearID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear SET garmin_gear_id = $2 WHERE id = $1`,
		gearID, garminGearID,
	)
	return err
}

type garminGearMatch struct {
	key, id string
	state   GarminGearState
}

// matchGarminGear returns the recorded gear of the given Garmin identifiers in
// their order. Merged gear is found as the gear it was merged into; converted
// gear has no ID.
func matchGarminGear(ctx context.Context, q Querier, userID string, keys []string) ([]garminGearMatch, error) {
	rows, err := q.Query(ctx, `SELECT g.garmin_gear_id, g.id::text, g.review_status='converted', COALESCE(m.id::text,'')
 FROM gear g LEFT JOIN LATERAL (`+mergedGearSQL("g.user_id", "g.id")+`) m ON g.review_status='converted'
 WHERE g.user_id=$1 AND g.garmin_gear_id=ANY($2::text[])
 ORDER BY array_position($2::text[],g.garmin_gear_id)`, userID, keys)
	if err != nil {
		return nil, fmt.Errorf("look up gear: %w", err)
	}
	matches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (garminGearMatch, error) {
		m := garminGearMatch{state: GarminGearKnown}
		var converted bool
		var merged string
		if err := row.Scan(&m.key, &m.id, &converted, &merged); err != nil {
			return m, err
		}
		if converted {
			m.id, m.state = merged, GarminGearMerged
			if merged == "" {
				m.state = GarminGearConverted
			}
		}
		return m, nil
	})
	if err != nil {
		return nil, fmt.Errorf("look up gear: %w", err)
	}
	return matches, nil
}

// GarminGear looks up the gear of the first recorded Garmin gear identifier.
// Only known and merged gear has an ID.
func (db *DB) GarminGear(ctx context.Context, userID string, keys ...string) (string, GarminGearState, error) {
	return garminGear(ctx, db.Pool, userID, keys)
}

func garminGear(ctx context.Context, q Querier, userID string, keys []string) (string, GarminGearState, error) {
	matches, err := matchGarminGear(ctx, q, userID, keys)
	if err != nil || len(matches) == 0 {
		return "", GarminGearNew, err
	}
	return matches[0].id, matches[0].state, nil
}

// FindGearIDByGarminID returns the local gear ID for a Garmin gear identifier.
func (db *DB) FindGearIDByGarminID(ctx context.Context, userID, garminGearID string) (string, error) {
	id, _, err := db.GarminGear(ctx, userID, garminGearID)
	if err == nil && id == "" {
		err = ErrGearNotFound
	}
	return id, err
}

// GearIDsByGarminID maps the given Garmin gear identifiers to the user's gear.
// All activities of an export share the result, never several users.
func (db *DB) GearIDsByGarminID(ctx context.Context, userID string, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	matches, err := matchGarminGear(ctx, db.Pool, userID, keys)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]string, len(matches))
	for _, m := range matches {
		if m.id != "" {
			ids[m.key] = m.id
		}
	}
	return ids, nil
}

// errGarminGearRecorded ends a creation that another import finished first.
var errGarminGearRecorded = errors.New("gear already recorded")

// ImportGarminGear resolves the same ordered UUID and PK candidates as
// activity linking and creates the gear unless one is recorded. Keep an
// existing PK key usable by older exports. The state is that before the call.
// New gear receives its first key, its retirement and its classification in
// one step, so that a repeated import never finds it without them. Only a
// specific type settles the classification.
func (db *DB) ImportGarminGear(ctx context.Context, userID string, keys []string, create *model.GearCreate, retired, typeSettled bool) (id string, state GarminGearState, err error) {
	if len(keys) == 0 || keys[0] == "" {
		return "", GarminGearNew, fmt.Errorf("missing gear identifier")
	}
	if id, state, err = db.GarminGear(ctx, userID, keys...); err != nil || state != GarminGearNew {
		return id, state, err
	}
	// Serialize fallback and UUID lookups even when the keys differ.
	claim := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('garmin_gear:' || $1,0))`, userID); err != nil {
			return err
		}
		_, found, err := garminGear(ctx, tx, userID, keys)
		if err == nil && found != GarminGearNew {
			return errGarminGearRecorded
		}
		return err
	}
	link := func(ctx context.Context, tx pgx.Tx, gearID string) error {
		id = gearID
		_, err := tx.Exec(ctx, `UPDATE gear SET garmin_gear_id=$3,garmin_type_settled=$4 WHERE id=$1 AND user_id=$2`, gearID, userID, keys[0], typeSettled)
		return err
	}
	err = translateWorkshopWrite(ctx, db, userID, func() error {
		return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
			if err := claim(ctx, tx); err != nil {
				return err
			}
			g, err := db.CreateGearTx(ctx, tx, userID, create)
			if err != nil {
				return err
			}
			if retired {
				if err := db.UpdateGearStatusTx(ctx, tx, g.ID, userID, workshop.StatusRetired); err != nil {
					return err
				}
			}
			return link(ctx, tx, g.ID)
		})
	}, func() error {
		at := time.Now().UTC()
		changes, err := gearCreateChanges(create, at)
		if err != nil {
			return err
		}
		if retired {
			change, err := workshopStatusChange(changes[0].Target, at, int64(len(changes)), workshop.StatusRetired)
			if err != nil {
				return err
			}
			changes = append(changes, change)
		}
		_, err = db.commitWorkshopCompatWith(ctx, userID, changes, workshopCommit{
			prepare: claim,
			record: func(ctx context.Context, tx pgx.Tx, preview WorkshopPreview, _ string) error {
				return link(ctx, tx, preview.References[changes[0].Target.LocalRef].ID)
			},
		})
		return err
	})
	if errors.Is(err, errGarminGearRecorded) || isUniqueViolation(err, "uq_gear_garmin_id") {
		return db.GarminGear(ctx, userID, keys...)
	}
	if err != nil {
		return "", GarminGearNew, fmt.Errorf("import gear: %w", err)
	}
	return id, GarminGearNew, nil
}

// garminTypeSettledSQL is the new garmin_type_settled when the user's change
// of imported gear meets the condition changed: the user's own classification
// is final.
func garminTypeSettledSQL(changed string) string {
	return `garmin_type_settled OR (garmin_gear_id IS NOT NULL AND (` + changed + `))`
}

type garminGearCorrection struct {
	userID, gearID            string
	legacyTypes, legacyScopes []string
	newType, newScope         string
	addElectric, specific     bool
}

// pending reports whether the item still needs the correction. An item that
// needs none is settled by a specific entry.
func (c garminGearCorrection) pending(ctx context.Context, tx pgx.Tx) (bool, error) {
	var legacy bool
	var currentType string
	err := tx.QueryRow(ctx, `
		SELECT (type,scope) IN (SELECT * FROM unnest($3::text[],$4::text[]))
		       AND NOT (modifiers ? 'is_electric'), type
		  FROM gear WHERE id=$1 AND user_id=$2 AND NOT garmin_type_settled AND `+workshop.NotConvertedSQL+` FOR UPDATE`,
		c.gearID, c.userID, c.legacyTypes, c.legacyScopes).Scan(&legacy, &currentType)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if legacy && (c.newType != currentType || c.addElectric) {
		return true, nil
	}
	if c.specific {
		err = c.settle(ctx, tx)
	}
	return false, err
}

func (c garminGearCorrection) settle(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE gear SET garmin_type_settled=$3 WHERE id=$1 AND user_id=$2`, c.gearID, c.userID, c.specific)
	return err
}

// CorrectGarminGearOnReimport updates gear from an older import once. It
// matches the entire legacy classification; the old importer supplied no
// modifiers and other switches are unrelated. A specific entry settles the type
// even when nothing changes, so a later choice of the user is final. An
// unspecific one leaves the item open for a more detailed export file.
func (db *DB) CorrectGarminGearOnReimport(
	ctx context.Context,
	userID, gearID string,
	legacyTypes []string,
	newType, newScope string,
	addElectric, specific bool,
) (corrected bool, err error) {
	c := garminGearCorrection{userID: userID, gearID: gearID, legacyTypes: legacyTypes, legacyScopes: make([]string, len(legacyTypes)),
		newType: newType, newScope: newScope, addElectric: addElectric, specific: specific}
	for i, legacyType := range legacyTypes {
		c.legacyScopes[i] = "other"
		if gt, ok := gear.LookupGearType(legacyType); ok && gt.Scope != "" {
			c.legacyScopes[i] = gt.Scope
		}
	}
	err = translateWorkshopWrite(ctx, db, userID, func() error {
		return db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
			if corrected, err = c.pending(ctx, tx); err != nil || !corrected {
				return err
			}
			_, err = tx.Exec(ctx, `
			UPDATE gear SET garmin_type_settled=$6,type=$3,scope=$4,
				modifiers=CASE WHEN $5 THEN modifiers || '{"is_electric":true}'::jsonb ELSE modifiers END
			WHERE id=$1 AND user_id=$2`, gearID, userID, newType, newScope, addElectric, specific)
			return err
		})
	}, func() (err error) {
		corrected, err = db.correctGarminGearDerived(ctx, c)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("correct garmin gear on re-import: %w", err)
	}
	return corrected, nil
}

// correctGarminGearDerived records the correction as an edit in the workshop.
func (db *DB) correctGarminGearDerived(ctx context.Context, c garminGearCorrection) (corrected bool, err error) {
	_, err = db.commitWorkshopDraft(ctx, c.userID, func(ctx context.Context, tx pgx.Tx, d *workshopDraft) (err error) {
		if corrected, err = c.pending(ctx, tx); err != nil || !corrected {
			return err
		}
		// The edit settles the type like one of the user's.
		d.recorded = c.settle
		target := workshopGear(c.gearID)
		recorded := d.s.projection.Identities[target]
		if recorded == nil {
			return ErrWorkshopTarget
		}
		return d.edit(target, c.newType, func(i *workshop.IdentityInput) {
			i.Scope = c.newScope
			// A new type normally brings its own sports in place of those of
			// the old type. The import corrects the type only, and the export
			// or the user may have named exactly those of the old type.
			i.ApplicableSportPredicates = recorded.ApplicableSportPredicates
			if c.addElectric {
				modifiers := map[string]any{"is_electric": true}
				maps.Copy(modifiers, i.Modifiers)
				i.Modifiers = modifiers
			}
		})
	})
	return err == nil && corrected, err
}
