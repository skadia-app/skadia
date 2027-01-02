package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Older endpoints, imports and the assistant keep working after an account
// has switched to the workshop. A request with exactly one meaning becomes a
// journal change planned and committed with the same validation as the
// workshop itself. Only a request that needs a choice (where a part goes,
// which records a removal affects, which currency a price uses) or that the
// plan rejects ends in a WorkshopConflictError.

// Reasons for a WorkshopConflictError. Clients show a matching explanation.
const (
	// The request rewrites or removes recorded history.
	WorkshopConflictHistory = "history"
	// A later move or status supersedes an external status request.
	WorkshopConflictOvertaken = "overtaken"
	// The request needs a position, an assembly or a time that only the
	// workshop can choose.
	WorkshopConflictMount = "mount"
	// A price needs a currency and payer that the request does not state.
	WorkshopConflictCost = "cost"
	// The task or rotation has several limits and the request does not tell
	// which one it means.
	WorkshopConflictLimit = "limit"
	// The planned change raises a blocking issue; it lists the issues.
	WorkshopConflictReview = "review"
)

// WorkshopConflictError explains why a request needs a workshop preview.
// errors.Is(err, ErrWorkshopPreviewRequired) holds for it.
type WorkshopConflictError struct {
	Reason string
	Issues []WorkshopIssue
}

func (e *WorkshopConflictError) Error() string {
	return ErrWorkshopPreviewRequired.Error() + ": " + e.Reason
}

func (e *WorkshopConflictError) Is(target error) bool { return target == ErrWorkshopPreviewRequired }

func workshopConflict(reason string) error { return &WorkshopConflictError{Reason: reason} }

// WorkshopConflictReason returns the reason of a conflict, "history" for a
// guarded write the database refused without one.
func WorkshopConflictReason(err error) (string, []WorkshopIssue) {
	if c, ok := errors.AsType[*WorkshopConflictError](err); ok {
		return c.Reason, c.Issues
	}
	return WorkshopConflictHistory, nil
}

func workshopCompatConflict(preview WorkshopPreview) error {
	blocking := preview.blocking()
	if len(blocking) == 0 {
		// Warnings stay with the account and appear in the workshop review,
		// as they do after the takeover.
		return nil
	}
	return &WorkshopConflictError{Reason: WorkshopConflictReview, Issues: blocking}
}

type workshopSourceKey struct{}

// Journal sources of derived changes. A user's own request is "manual".
const (
	WorkshopSourceImport    = "import"
	WorkshopSourceAssistant = "assistant"
)

// WithWorkshopSource records who caused the changes derived in ctx.
func WithWorkshopSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, workshopSourceKey{}, source)
}

func workshopSource(ctx context.Context) string {
	if s, ok := ctx.Value(workshopSourceKey{}).(string); ok && s != "" {
		return s
	}
	return "manual"
}

type workshopRequestKey struct{}

type workshopRequestName struct {
	cause   string
	commits int
}

// WithWorkshopRequest names the cause of the changes derived in ctx, such as
// a confirmed assistant action. A caller that runs again for the same cause,
// because what follows the journal entry failed, gets the recorded result
// instead of a second entry. Each run needs a context of its own: its commits
// are counted.
func WithWorkshopRequest(ctx context.Context, cause string) context.Context {
	return context.WithValue(ctx, workshopRequestKey{}, &workshopRequestName{cause: cause})
}

func formatWorkshopRequestID(userID, cause string, seq int) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, fmt.Appendf(nil, "workshop:%s:%s:%d", userID, cause, seq)).String()
}

func workshopRequestID(ctx context.Context, userID string) string {
	name, ok := ctx.Value(workshopRequestKey{}).(*workshopRequestName)
	if !ok {
		return uuid.NewString()
	}
	// The changes of one cause are committed in a fixed order.
	name.commits++
	return formatWorkshopRequestID(userID, name.cause, name.commits)
}

// peekWorkshopRequestID returns the request ID the next derived commit in ctx
// would use, without advancing the counter.
func peekWorkshopRequestID(ctx context.Context, userID string) (string, bool) {
	name, ok := ctx.Value(workshopRequestKey{}).(*workshopRequestName)
	if !ok {
		return "", false
	}
	return formatWorkshopRequestID(userID, name.cause, name.commits+1), true
}

// WorkshopTakenOver reports whether the account uses the journal.
func (db *DB) WorkshopTakenOver(ctx context.Context, userID string) (bool, error) {
	return workshopActive(ctx, db.Pool, userID)
}

// translateWorkshop runs a legacy write unless the account has switched or
// switches while it runs; then it commits the derived journal change.
func translateWorkshop[T any](ctx context.Context, db *DB, userID string, legacy func() (T, error), derived func() (T, error)) (T, error) {
	on, err := db.WorkshopTakenOver(ctx, userID)
	if err != nil {
		var zero T
		return zero, err
	}
	if !on {
		v, err := legacy()
		if !errors.Is(err, ErrWorkshopPreviewRequired) {
			return v, err
		}
		// The guard refuses legacy writes only once the takeover committed.
		if on, err2 := db.WorkshopTakenOver(ctx, userID); err2 != nil || !on {
			return v, err
		}
	}
	return derived()
}

// translateWorkshopWrite is translateWorkshop for a write without a result.
func translateWorkshopWrite(ctx context.Context, db *DB, userID string, legacy, derived func() error) error {
	write := func(run func() error) func() (struct{}, error) {
		return func() (struct{}, error) { return struct{}{}, run() }
	}
	_, err := translateWorkshop(ctx, db, userID, write(legacy), write(derived))
	return err
}

func (db *DB) commitWorkshopCompat(ctx context.Context, userID string, changes []WorkshopChange) (WorkshopResult, error) {
	return db.commitWorkshopCompatWith(ctx, userID, changes, workshopCommit{})
}

// commitWorkshopCompatWith commits derived changes together with the steps of
// c that belong to the same write.
func (db *DB) commitWorkshopCompatWith(ctx context.Context, userID string, changes []WorkshopChange, c workshopCommit) (WorkshopResult, error) {
	c.source = workshopSource(ctx)
	return db.commitWorkshop(ctx, userID, WorkshopRequest{RequestID: workshopRequestID(ctx, userID), Changes: changes}, c)
}

func workshopIdentityChange(kind string, target WorkshopRef, at time.Time, order int64, identity workshop.IdentityInput) (WorkshopChange, error) {
	body := map[string]any{"identity": identity}
	if kind == "create" {
		// Older requests never received catalog suggestions; their fields
		// are the complete selection.
		body["skipAttributeDefaults"] = true
	}
	data, err := json.Marshal(body)
	return WorkshopChange{Kind: kind, Target: target, At: at, Order: order, Data: data}, err
}

func workshopMoveChange(part WorkshopRef, at time.Time, order int64, moves ...workshop.Move) (WorkshopChange, error) {
	data, err := json.Marshal(map[string]any{"moves": moves})
	return WorkshopChange{Kind: "move", Target: part, At: at, Order: order, Data: data}, err
}

func workshopStatusChange(target WorkshopRef, at time.Time, order int64, state string) (WorkshopChange, error) {
	data, err := json.Marshal(map[string]string{"state": state})
	return WorkshopChange{Kind: "status", Target: target, At: at, Order: order, Data: data}, err
}

func trimmedValue(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func gearCreateIdentity(create *model.GearCreate) workshop.IdentityInput {
	identity := workshop.IdentityInput{Name: create.Name, TypeKey: create.Type, Scope: create.Scope,
		SubType: trimmedValue(create.SubType), Brand: trimmedValue(create.Brand), Model: trimmedValue(create.Model),
		PurchasedAt: trimmedValue(create.PurchasedAt), Notes: trimmedValue(create.Notes),
		Attributes: create.Attributes, Modifiers: create.Modifiers}
	switch {
	case create.ApplicableSportPredicates != nil:
		identity.ApplicableSportPredicates = *create.ApplicableSportPredicates
	case create.DefaultSportPredicates != nil:
		identity.ApplicableSportPredicates = *create.DefaultSportPredicates
	}
	return identity
}

func componentCreateIdentity(c model.GearComponentInput) (workshop.IdentityInput, error) {
	if c.PurchasePrice != nil {
		return workshop.IdentityInput{}, workshopConflict(WorkshopConflictCost)
	}
	if c.IsRetired != nil && *c.IsRetired {
		return workshop.IdentityInput{}, workshopConflict(WorkshopConflictHistory)
	}
	// The catalog accepts or rejects a type that does not resolve.
	typeKey := gearpkg.Schema.ComponentTypeResolver().ResolveOrKeep(c.Type)
	if c.TypeKey != nil && strings.TrimSpace(*c.TypeKey) != "" {
		typeKey = strings.TrimSpace(*c.TypeKey)
	}
	return workshop.IdentityInput{Name: c.Name, TypeKey: typeKey, Brand: trimmedValue(c.Brand), Model: trimmedValue(c.Model),
		PurchasedAt: trimmedValue(c.PurchaseDate), Notes: trimmedValue(c.Notes), SerialNumber: trimmedValue(c.SerialNumber),
		WeightG: c.WeightG, Attributes: c.Attributes, PresetGearTypeKey: trimmedValue(c.PresetGearTypeKey)}, nil
}

// createGearDerived registers the gear and its initial parts, mounted on it
// from now on, in one journal request.
func (db *DB) createGearDerived(ctx context.Context, userID string, create *model.GearCreate) (*model.Gear, error) {
	return db.workshopWriter(userID).CreateGear(ctx, create)
}

func (w *WorkshopWriter) CreateGear(ctx context.Context, create *model.GearCreate) (*model.Gear, error) {
	changes, err := gearCreateChanges(create, w.instant())
	if err != nil {
		return nil, err
	}
	result, err := w.writeWorkshopChanges(ctx, changes, workshopCommit{})
	if err != nil {
		return nil, err
	}
	return ownedGearOn(ctx, w.reader(), w.owner, result.References[changes[0].Target.LocalRef].ID)
}

// gearCreateChanges registers the gear first and then its parts.
func gearCreateChanges(create *model.GearCreate, at time.Time) ([]WorkshopChange, error) {
	gearRef := WorkshopRef{Kind: workshop.GearTarget, LocalRef: "gear"}
	created := gearRef
	created.createID = create.ID
	change, err := workshopIdentityChange("create", created, at, 0, gearCreateIdentity(create))
	if err != nil {
		return nil, err
	}
	changes := []WorkshopChange{change}
	var moves []workshop.Move
	for i, c := range create.Components {
		if c.ParentComponentID != nil && *c.ParentComponentID != "" {
			return nil, workshopConflict(WorkshopConflictMount)
		}
		identity, err := componentCreateIdentity(c)
		if err != nil {
			return nil, err
		}
		part := WorkshopRef{Kind: workshop.PartTarget, LocalRef: fmt.Sprintf("part%d", i)}
		change, err := workshopIdentityChange("create", part, at, int64(len(changes)), identity)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
		moves = append(moves, workshop.Move{PartID: part.LocalRef, GearID: gearRef.LocalRef, Slot: trimmedValue(c.SlotKey)})
	}
	for _, m := range moves {
		change, err := workshopMoveChange(WorkshopRef{Kind: workshop.PartTarget, LocalRef: m.PartID}, at, int64(len(changes)), m)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (db *DB) ownedGear(ctx context.Context, userID, id string) (*model.Gear, error) {
	return ownedGearOn(ctx, db.Pool, userID, id)
}

func ownedGearOn(ctx context.Context, q Querier, userID, id string) (*model.Gear, error) {
	g, err := scanGear(q.QueryRow(ctx, `SELECT `+gearSelectCols+` FROM gear WHERE user_id=$1 AND id=$2`, userID, id))
	if err != nil {
		return nil, fmt.Errorf("read gear: %w", err)
	}
	if g == nil {
		return nil, ErrGearNotFound
	}
	return gearWithComponents(ctx, q, g)
}

// createComponentDerived registers the part and mounts it on the gear from
// now on, as the older endpoint did.
func (db *DB) createComponentDerived(ctx context.Context, userID, gearID string, create *model.GearComponentCreate) (*model.GearComponent, error) {
	return db.workshopWriter(userID).CreateComponent(ctx, gearID, create)
}

func (w *WorkshopWriter) CreateComponent(ctx context.Context, gearID string, create *model.GearComponentCreate) (*model.GearComponent, error) {
	result, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		return d.createPart("part", componentInput(create), gearID, d.at)
	})
	if err != nil {
		return nil, err
	}
	return ownedComponentOn(ctx, w.reader(), w.owner, result.References["part"].ID)
}

func componentInput(create *model.GearComponentCreate) model.GearComponentInput {
	return model.GearComponentInput{Name: create.Name, Type: create.Type, ParentComponentID: create.ParentComponentID,
		Brand: create.Brand, Model: create.Model, PurchasePrice: create.PurchasePrice, PurchaseDate: create.PurchaseDate,
		WeightG: create.WeightG, SerialNumber: create.SerialNumber, Notes: create.Notes, PresetGearTypeKey: create.PresetGearTypeKey}
}

// approveGearDerived confirms a document proposal with its recorded values.
// Confirmed gear stays as it is.
func (db *DB) approveGearDerived(ctx context.Context, userID, gearID string) (*model.Gear, error) {
	var typeKey, review string
	err := db.Pool.QueryRow(ctx, `SELECT type,review_status FROM gear WHERE user_id=$1 AND id=$2 AND `+workshop.NotConvertedSQL, userID, gearID).Scan(&typeKey, &review)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGearNotFound
	}
	if err != nil {
		return nil, err
	}
	if workshop.Confirmed(review) {
		return db.ownedGear(ctx, userID, gearID)
	}
	change, err := workshopIdentityChange("approve", WorkshopRef{Kind: workshop.GearTarget, ID: gearID}, time.Now().UTC(), 0,
		workshop.IdentityInput{TypeKey: typeKey, ApproveProposal: true})
	if err != nil {
		return nil, err
	}
	if _, err := db.commitWorkshopCompat(ctx, userID, []WorkshopChange{change}); err != nil {
		return nil, err
	}
	return db.ownedGear(ctx, userID, gearID)
}

// RecordGearStatus records a gear status change on a switched account at
// the stated timestamp or day, or now when when is empty.
func (db *DB) RecordGearStatus(ctx context.Context, userID, gearID, status, when string) error {
	return db.workshopWriter(userID).RecordGearStatus(ctx, gearID, status, when)
}

func (w *WorkshopWriter) RecordGearStatus(ctx context.Context, gearID, status, when string) error {
	if status != workshop.StatusActive && status != workshop.StatusStored && status != workshop.StatusRetired {
		return invalidWorkshopf(WorkshopInvalidData, "gear status %q", status)
	}
	_, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		gear := workshopGear(gearID)
		at, err := d.statusTime(gear, status, when)
		if err != nil {
			return err
		}
		return d.status(gear, status, at)
	})
	if errors.Is(err, ErrWorkshopTarget) {
		return ErrGearNotFound
	}
	return err
}

// workshopInstantIn reads a timestamp or a calendar day; a day starts at
// midnight in zone.
func workshopInstantIn(zone, value string) (time.Time, error) {
	return workshopInstantBefore(zone, value, time.Now())
}

func workshopInstantBefore(zone, value string, now time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		loc, err := workshop.LoadZone(zone)
		if err != nil {
			return time.Time{}, err
		}
		if at, _, err = timezone.CivilRange(value, value, loc); err != nil {
			return time.Time{}, invalidWorkshopf(WorkshopInvalidTime, "date %q", value)
		}
	}
	if at.After(now) {
		return time.Time{}, invalidWorkshopf(WorkshopInvalidTime, "future date")
	}
	return at.UTC(), nil
}

// componentStatusDerived takes a part off its gear into storage or
// retirement. Putting a part back into use needs a chosen place.
func (db *DB) componentStatusDerived(ctx context.Context, userID, componentID, status string) error {
	return db.workshopWriter(userID).UpdateComponentStatus(ctx, componentID, status)
}

func (w *WorkshopWriter) UpdateComponentStatus(ctx context.Context, componentID, status string) error {
	_, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		return d.status(workshopPart(componentID), status, d.at)
	})
	if errors.Is(err, ErrWorkshopTarget) {
		return ErrComponentNotFound
	}
	return err
}
