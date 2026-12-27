package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// GearMetadataPatch describes safe metadata and per-key attribute updates for
// an existing gear item. Unmentioned attributes stay untouched.
type GearMetadataPatch struct {
	Name             *string
	Brand            *string
	Model            *string
	Notes            *string
	AttributeChanges map[string]any
}

// GearMetadataPatchError reports a safe, value-free validation failure from
// preparing or applying a GearMetadataPatch.
type GearMetadataPatchError struct {
	Message string
}

func (e *GearMetadataPatchError) Error() string { return e.Message }

var (
	// ErrGearNotEditable is returned when a gear item's review status forbids
	// metadata updates (such as rejected proposals).
	ErrGearNotEditable = errors.New("gear cannot be modified in its current review status")
	// ErrGearWritePathChanged is returned when the account's workshop state or
	// the gear's review status changed while acquiring the write lock.
	ErrGearWritePathChanged = errors.New("gear write path changed while locking")
)

type lockedGearMetadataRow struct {
	name       string
	typeKey    string
	brand      *string
	model      *string
	notes      *string
	review     string
	attributes map[string]any
}

// PrepareGearMetadataPatch checks ownership, review status and, when
// attribute_changes are present, validates the merged attribute copy using the
// same rules as writing. It returns the current gear name for the confirmation
// summary and never exposes stored attribute values in errors.
func (db *DB) PrepareGearMetadataPatch(ctx context.Context, userID, gearID string, patch GearMetadataPatch) (string, error) {
	switched, err := db.WorkshopTakenOver(ctx, userID)
	if err != nil {
		return "", err
	}
	row, err := readGearMetadataRow(ctx, db.Pool, userID, gearID, false)
	if err != nil {
		return "", err
	}
	switch row.review {
	case workshop.ReviewConverted:
		return "", ErrGearNotFound
	case workshop.ReviewRejected:
		return "", ErrGearNotEditable
	case workshop.ReviewPending:
		if _, err := db.mergeAndValidateLegacyGearAttributes(ctx, db.Pool, userID, row.typeKey, row.attributes, patch); err != nil {
			return "", err
		}
		return row.name, nil
	case workshop.ReviewNone, workshop.ReviewConfirmed:
		if !switched {
			if _, err := db.mergeAndValidateLegacyGearAttributes(ctx, db.Pool, userID, row.typeKey, row.attributes, patch); err != nil {
				return "", err
			}
			return row.name, nil
		}
		var gearName string
		err := db.withWorkshopPreview(ctx, userID, func(_ pgx.Tx, s *workshopSnapshot) error {
			target := workshopGear(gearID)
			if _, err := s.resolve(target.Kind, target.ID); err != nil {
				return err
			}
			current := s.projection.Identities[target]
			if current == nil {
				return ErrWorkshopTarget
			}
			gearName = current.Name
			_, err := applyAndValidateWorkshopGearPatch(s, target, current.IdentityInput, patch)
			return err
		})
		if errors.Is(err, ErrWorkshopTarget) {
			return "", ErrGearNotFound
		}
		if err != nil {
			return "", err
		}
		return gearName, nil
	default:
		return "", ErrGearNotEditable
	}
}

// ApplyGearMetadataPatchAssistant applies a confirmed metadata patch over one
// of three write paths depending on the account's workshop state and the
// gear's review status:
//   - Legacy account: RequireLegacyWorkshopTx before locking the gear row,
//     then UpdateGearTx inside the action transaction tx.
//   - Pending proposal on a switched account: shareWorkshop before locking the
//     gear row, then UpdateGearTx inside tx (no journal entry).
//   - Confirmed gear on a switched account: commitWorkshopDraft in its own
//     transaction with the exclusive workshop lock, never holding a gear row
//     lock in tx. On retry of the same request after an audit completion
//     failure, an existing journal request record counts as success without
//     reloading the gear row.
func (db *DB) ApplyGearMetadataPatchAssistant(ctx context.Context, tx pgx.Tx, userID, gearID string, patch GearMetadataPatch) (bool, error) {
	if state := workshopActionStateFrom(ctx); state != nil && state.settled {
		return state.unchanged, nil
	}
	switched, err := db.WorkshopTakenOver(ctx, userID)
	if err != nil {
		return false, err
	}
	if !switched {
		return db.applyGearMetadataPatchLegacyTx(ctx, tx, userID, gearID, patch)
	}
	if reqID, ok := peekWorkshopRequestID(ctx, userID); ok {
		var recorded bool
		if err := db.Pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM workshop_requests WHERE user_id = $1 AND id = $2)`,
			userID, reqID,
		).Scan(&recorded); err != nil {
			return false, fmt.Errorf("check workshop request: %w", err)
		}
		if recorded {
			if state := workshopActionStateFrom(ctx); state != nil {
				state.settled = true
				state.unchanged = false
			}
			return false, nil
		}
	}
	var review string
	err = db.Pool.QueryRow(ctx, `SELECT review_status FROM gear WHERE id = $1 AND user_id = $2`, gearID, userID).Scan(&review)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrGearNotFound
	}
	if err != nil {
		return false, fmt.Errorf("read gear review status: %w", err)
	}
	switch review {
	case workshop.ReviewConverted:
		return false, ErrGearNotFound
	case workshop.ReviewRejected:
		return false, ErrGearNotEditable
	case workshop.ReviewPending:
		return db.applyGearMetadataPatchProposalTx(ctx, tx, userID, gearID, patch)
	case workshop.ReviewNone, workshop.ReviewConfirmed:
		unchanged, err := db.applyGearMetadataPatchWorkshop(ctx, userID, gearID, patch)
		if err == nil {
			if state := workshopActionStateFrom(ctx); state != nil {
				state.settled = true
				state.unchanged = unchanged
			}
		}
		return unchanged, err
	default:
		return false, ErrGearNotEditable
	}
}

func (db *DB) applyGearMetadataPatchLegacyTx(ctx context.Context, tx pgx.Tx, userID, gearID string, patch GearMetadataPatch) (bool, error) {
	if err := RequireLegacyWorkshopTx(ctx, tx, userID); err != nil {
		return false, err
	}
	row, err := readGearMetadataRow(ctx, tx, userID, gearID, true)
	if err != nil {
		return false, err
	}
	if row.review == workshop.ReviewConverted {
		return false, ErrGearNotFound
	}
	if row.review == workshop.ReviewRejected {
		return false, ErrGearNotEditable
	}
	return db.applyLockedGearMetadataPatchTx(ctx, tx, userID, gearID, row, patch)
}

func (db *DB) applyGearMetadataPatchProposalTx(ctx context.Context, tx pgx.Tx, userID, gearID string, patch GearMetadataPatch) (bool, error) {
	if err := shareWorkshop(ctx, tx, userID); err != nil {
		return false, err
	}
	active, err := workshopActive(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	if !active {
		return false, ErrGearWritePathChanged
	}
	row, err := readGearMetadataRow(ctx, tx, userID, gearID, true)
	if err != nil {
		return false, err
	}
	switch row.review {
	case workshop.ReviewConverted:
		return false, ErrGearNotFound
	case workshop.ReviewRejected:
		return false, ErrGearNotEditable
	case workshop.ReviewPending:
	default:
		// The proposal was confirmed while acquiring locks; never start a
		// journal transaction while holding a gear row lock.
		return false, ErrGearWritePathChanged
	}
	return db.applyLockedGearMetadataPatchTx(ctx, tx, userID, gearID, row, patch)
}

func (db *DB) applyLockedGearMetadataPatchTx(ctx context.Context, tx pgx.Tx, userID, gearID string, row lockedGearMetadataRow, patch GearMetadataPatch) (bool, error) {
	update := &model.GearUpdate{
		Name:  patch.Name,
		Brand: patch.Brand,
		Model: patch.Model,
		Notes: patch.Notes,
	}
	merged, err := db.mergeAndValidateLegacyGearAttributes(ctx, tx, userID, row.typeKey, row.attributes, patch)
	if err != nil {
		return false, err
	}
	update.Attributes = merged
	if gearMetadataUpdateUnchanged(row, update) {
		return true, nil
	}
	g, err := db.UpdateGearTx(ctx, tx, gearID, update)
	if err != nil {
		return false, err
	}
	if g == nil {
		return false, ErrGearNotFound
	}
	return false, nil
}

func (db *DB) applyGearMetadataPatchWorkshop(ctx context.Context, userID, gearID string, patch GearMetadataPatch) (bool, error) {
	var unchanged bool
	_, err := db.commitWorkshopDraft(WithWorkshopSource(ctx, WorkshopSourceAssistant), userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		unchanged = false
		if d.s.takeover == nil {
			return ErrGearWritePathChanged
		}
		target := workshopGear(gearID)
		item, exists := d.s.byTarget[target]
		if !exists || item.Review == workshop.ReviewConverted {
			return ErrGearNotFound
		}
		if item.Review == workshop.ReviewRejected {
			return ErrGearNotEditable
		}
		if !workshop.Confirmed(item.Review) {
			return ErrGearWritePathChanged
		}
		current := d.s.projection.Identities[target]
		if current == nil {
			return ErrGearNotFound
		}
		recorded := current.IdentityInput
		recorded.ApproveProposal = false
		edited, err := applyAndValidateWorkshopGearPatch(d.s, target, recorded, patch)
		if err != nil {
			return err
		}
		if d.sameIdentity(target, recorded, edited) {
			unchanged = true
			return nil
		}
		return d.add(workshopIdentityChange("edit", WorkshopRef{Kind: target.Kind, ID: target.ID}, d.at, 0, edited))
	})
	if errors.Is(err, ErrWorkshopTarget) {
		return false, ErrGearNotFound
	}
	if err != nil {
		return false, err
	}
	return unchanged, nil
}

func (db *DB) mergeAndValidateLegacyGearAttributes(ctx context.Context, q Querier, userID, typeKey string, current map[string]any, patch GearMetadataPatch) (map[string]any, error) {
	if len(patch.AttributeChanges) == 0 {
		return nil, nil
	}
	cat, _, err := loadGearCatalogTx(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	merged := applyGearAttributeChanges(current, patch.AttributeChanges)
	if verr := gearpkg.ValidateGearFields(cat.GearSchema, typeKey, merged); verr != nil {
		return nil, &GearMetadataPatchError{Message: verr.SafeMessage()}
	}
	return merged, nil
}

func readGearMetadataRow(ctx context.Context, q Querier, userID, gearID string, forUpdate bool) (lockedGearMetadataRow, error) {
	query := `SELECT name, type, brand, model, notes, review_status, attributes FROM gear WHERE id = $1 AND user_id = $2`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	var row lockedGearMetadataRow
	var attrsJSON []byte
	err := q.QueryRow(ctx, query, gearID, userID).Scan(
		&row.name, &row.typeKey, &row.brand, &row.model, &row.notes, &row.review, &attrsJSON,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrGearNotFound
	}
	if err != nil {
		return row, fmt.Errorf("read gear metadata: %w", err)
	}
	if len(attrsJSON) > 0 && string(attrsJSON) != "{}" {
		if err := json.Unmarshal(attrsJSON, &row.attributes); err != nil {
			return row, fmt.Errorf("decode gear attributes: %w", err)
		}
	}
	if row.attributes == nil {
		row.attributes = map[string]any{}
	}
	return row, nil
}

func applyAndValidateWorkshopGearPatch(s *workshopSnapshot, target workshop.Target, base workshop.IdentityInput, patch GearMetadataPatch) (workshop.IdentityInput, error) {
	edited := base
	edited.ApproveProposal = false
	setTrimmed(&edited.Name, patch.Name)
	setTrimmed(&edited.Brand, patch.Brand)
	setTrimmed(&edited.Model, patch.Model)
	setTrimmed(&edited.Notes, patch.Notes)
	if len(patch.AttributeChanges) == 0 {
		return edited, nil
	}
	merged := edited.RecordAttributes(target)
	edited.SerialNumber = ""
	for k, v := range patch.AttributeChanges {
		merged[k] = gearpkg.CloneJSONValue(v)
	}
	edited.Attributes = merged
	if err := edited.NormalizeSerial(); err != nil {
		return workshop.IdentityInput{}, &GearMetadataPatchError{Message: "serial_number has an invalid value"}
	}
	c := s.catalog
	c.ComponentAttributeDefaults, c.GearAttributeDefaults = nil, nil
	c = s.projection.WithRecorded(c, target, edited)
	if _, err := workshop.ResolveIdentity(c, target, edited); err != nil {
		if verr, ok := errors.AsType[*gearpkg.ValidationError](err); ok {
			return workshop.IdentityInput{}, &GearMetadataPatchError{Message: verr.SafeMessage()}
		}
		return workshop.IdentityInput{}, &GearMetadataPatchError{Message: "gear attributes are invalid"}
	}
	return edited, nil
}

func applyGearAttributeChanges(current, changes map[string]any) map[string]any {
	out := make(map[string]any, len(current)+len(changes))
	for k, v := range current {
		out[k] = gearpkg.CloneJSONValue(v)
	}
	for k, v := range changes {
		out[k] = gearpkg.CloneJSONValue(v)
	}
	return out
}

func gearMetadataUpdateUnchanged(row lockedGearMetadataRow, update *model.GearUpdate) bool {
	if update.Name != nil && *update.Name != row.name {
		return false
	}
	if update.Brand != nil && !stringPtrEqualValue(row.brand, *update.Brand) {
		return false
	}
	if update.Model != nil && !stringPtrEqualValue(row.model, *update.Model) {
		return false
	}
	if update.Notes != nil && !stringPtrEqualValue(row.notes, *update.Notes) {
		return false
	}
	if update.Attributes != nil && !jsonValuesEqual(row.attributes, update.Attributes) {
		return false
	}
	return true
}

func stringPtrEqualValue(stored *string, want string) bool {
	if stored == nil {
		return false
	}
	return *stored == want
}
