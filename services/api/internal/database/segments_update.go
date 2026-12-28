package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

const maxSegmentVersionNoteRunes = 500

// UpdateSegment changes settings and access of a segment. Fields that already
// have the requested value are no change. Name, description, terrain and access
// change the segment only. What else changes is written to the version of today
// or, with VersionChange, to a new one; classifySegmentChange says when the user
// has to choose. Making a segment public goes through
// PublishSegmentAndSeedRecalculationRun. Sharing with more people may need
// PrivacyZoneConfirmed. The result is nil when the segment does not exist or may
// not be edited.
func (db *DB) UpdateSegment(ctx context.Context, segmentID, userID string, isAdmin bool, update *model.SegmentUpdate) (*model.UpdatedSegment, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin segment update tx: %w", err)
	}
	defer tx.Rollback(ctx)

	current, err := lockSegmentForUpdateTx(ctx, tx, segmentID, userID, isAdmin)
	if err != nil || current == nil {
		return nil, err
	}
	now, err := currentDBTimeTx(ctx, tx)
	if err != nil {
		return nil, err
	}

	// Derive defaults from the locked row, not the handler's earlier read.
	normalized := *update
	update = &normalized
	statedSettings := update.State != "" && submitsGuardedFields(update)
	fieldErr := current.normalizeUpdate(update)
	changes := segmentMetadataChanges(update)
	if current.segmentType == SegmentTypeLap {
		update = changes.fixLapFields(current, update)
	}
	unversioned := len(changes.set)

	access := current.plannedAccessUpdate(update)
	next, changeErr := changes.addVersionedFields(current, update)
	var change segmentChange
	if changeErr == nil {
		change, changeErr = classifySegmentChange(current.segmentSettings, next)
	}
	touched := len(changes.set) > unversioned
	if err := current.authorizeUpdate(userID, update, access, change, changeErr); err != nil {
		return nil, err
	}

	// Guarded edits and every version_change require the current edit state
	// read after locking the segment. A supplied state is also checked when the
	// submitted fields change nothing: another edit may have saved the same value
	// or a type that drops the submitted detail. Pure name/description edits skip
	// the check even if a stale state was supplied.
	needsState := statedSettings || update.VersionChange != nil || touched || access.changed || current.profileChanged(update) || changeErr != nil
	editState, err := verifySegmentEditStateTx(ctx, tx, segmentID, userID, isAdmin, now, needsState, update.State)
	if err != nil {
		return nil, err
	}

	if err := cmp.Or(fieldErr, changeErr); err != nil {
		return nil, err
	}
	vc, err := current.validateUpdate(update, touched, editState, now)
	if err != nil {
		return nil, err
	}
	if change.ambiguous && !vc.answered && current.ownerID == userID {
		return nil, segmentChangeKindRequiredTx(ctx, tx, segmentID, editState, change)
	}

	runID, err := db.applySegmentUpdateTx(ctx, tx, segmentID, userID, now, segmentEdit{
		current: current, update: update, access: access, changes: changes, change: change, version: vc,
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit segment update tx: %w", err)
	}

	segment, err := db.GetSegmentWithOptions(ctx, segmentID, userID, isAdmin, GetSegmentOptions{IncludeState: true})
	if err != nil || segment == nil {
		return nil, err
	}
	return &model.UpdatedSegment{Segment: *segment, RecalculationRunID: runID}, nil
}

// InvalidSegmentField identifies malformed input independently of timeline rules.
type InvalidSegmentField string

func (e InvalidSegmentField) Unwrap() error { return ErrSegmentValidation }

func (e InvalidSegmentField) Error() string { return string(e) }

var ErrUnsupportedNewVersion = errors.New("new_version is no longer supported; use version_change")

func (s *segmentUpdateState) normalizeUpdate(update *model.SegmentUpdate) error {
	kind := s.segmentType
	if update.SegmentType != nil {
		kind = *update.SegmentType
	}
	climb := s.climbType
	if update.ClimbType != nil {
		climb = *update.ClimbType
	}
	if update.ElevationKind != nil || climb != s.climbType || kind != s.segmentType || kind == SegmentTypeLap {
		elevation, err := SegmentElevationKind(kind, climb, update.ElevationKind)
		if err != nil {
			return InvalidSegmentField(err.Error())
		}
		update.ElevationKind = &elevation
	}
	if kind == SegmentTypeLap {
		update.ClimbType = new("standard")
	}
	// Managed lifts reject submitted details, including fields that a
	// normal lift would silently discard as inapplicable.
	if !s.mapLift && update.SegmentTypeMeta != nil {
		meta, err := SegmentTypeMetaForType(*update.SegmentTypeMeta, kind)
		if err != nil {
			return InvalidSegmentField("segment_type_meta: invalid JSON")
		}
		update.SegmentTypeMeta = &meta
	}
	return nil
}

// submitsGuardedFields reports whether the request contains more than a name and
// a description, before defaults are derived from the stored segment.
func submitsGuardedFields(update *model.SegmentUpdate) bool {
	return update.SegmentType != nil || update.SegmentTypeMeta != nil || update.TerrainType != nil ||
		update.ClimbType != nil || update.ElevationKind != nil || update.Visibility != nil ||
		update.AccessScopeID != nil || len(update.AllowedPredicates) > 0 || update.Bidirectional != nil
}

func (s *segmentUpdateState) profileChanged(update *model.SegmentUpdate) bool {
	return differs(update.TerrainType, s.terrainType) || differs(update.ClimbType, s.climbType) || differs(update.ElevationKind, s.elevationKind)
}

func (s *segmentUpdateState) authorizeUpdate(userID string, update *model.SegmentUpdate, access segmentAccessUpdate, change segmentChange, changeErr error) error {
	if s.ownerID == userID {
		return nil
	}
	if access.changed && access.visibility != "private" && s.visibility != "public" && !s.mapLift {
		return ErrSegmentNotAuthorized
	}
	if update.VersionChange != nil && update.VersionChange.Kind == model.SegmentVersionChangeChangedSince {
		return ErrSegmentSettingsOwnerOnly
	}
	rules := change.rules
	if changeErr != nil {
		rules = differs(update.SegmentType, s.segmentType) || len(update.AllowedPredicates) > 0 ||
			update.Bidirectional != nil && *update.Bidirectional != s.bidirectional
	}
	if !s.mapLift && rules {
		return ErrSegmentSettingsOwnerOnly
	}
	return nil
}

func verifySegmentEditStateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool, now time.Time, needsState bool, requestedState string) (segmentEditState, error) {
	if !needsState {
		return segmentEditState{}, nil
	}
	if strings.TrimSpace(requestedState) == "" {
		return segmentEditState{}, ErrSegmentStateRequired
	}
	editState, err := readSegmentEditState(ctx, tx, segmentID, userID, isAdmin, &now)
	if err != nil {
		return segmentEditState{}, err
	}
	if requestedState != editState.token {
		return segmentEditState{}, ErrSegmentChanged
	}
	return editState, nil
}

func (s *segmentUpdateState) validateUpdate(update *model.SegmentUpdate, touched bool, editState segmentEditState, now time.Time) (parsedSegmentVersionChange, error) {
	if len(update.NewVersion) > 0 {
		return parsedSegmentVersionChange{}, ErrUnsupportedNewVersion
	}
	if update.Visibility != nil {
		switch *update.Visibility {
		case "private", "shared":
		case "public":
			if s.visibility != "public" {
				return parsedSegmentVersionChange{}, InvalidSegmentField("use POST /segments/{id}/publish to publish a non-public segment")
			}
		default:
			return parsedSegmentVersionChange{}, InvalidSegmentField("visibility must be 'public', 'private', or 'shared'")
		}
	}
	if update.SegmentType != nil {
		if !IsValidSegmentType(*update.SegmentType) {
			return parsedSegmentVersionChange{}, InvalidSegmentField("invalid segment_type")
		}
		if err := checkSegmentTypeChange(s.segmentType, *update.SegmentType); err != nil {
			return parsedSegmentVersionChange{}, err
		}
	}
	vc, err := parseSegmentVersionChange(update.VersionChange)
	if err != nil {
		return parsedSegmentVersionChange{}, err
	}
	if err := s.checkSettingsUpdate(update, vc.newVersion || touched); err != nil {
		return parsedSegmentVersionChange{}, err
	}
	if err := validateNewSegmentVersionStart(editState, vc, now); err != nil {
		return parsedSegmentVersionChange{}, err
	}
	return vc, nil
}

func validateNewSegmentVersionStart(editState segmentEditState, vc parsedSegmentVersionChange, now time.Time) error {
	if !vc.newVersion {
		return nil
	}
	if editState.readOnly {
		return ErrSegmentVersionsReadOnly
	}
	if vc.validFromAt.After(now) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartFuture}
	}
	if editState.currentValidFromAt != nil && !vc.validFromAt.After(*editState.currentValidFromAt) {
		return &SegmentVersionStartInvalidError{Reason: SegmentVersionStartNotAfterPrevious}
	}
	return nil
}

type segmentEdit struct {
	current *segmentUpdateState
	update  *model.SegmentUpdate
	access  segmentAccessUpdate
	changes segmentChanges
	change  segmentChange
	version parsedSegmentVersionChange
}

func (db *DB) applySegmentUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, now time.Time, edit segmentEdit) (*string, error) {
	vc := edit.version
	var before SegmentVersionSnapshot
	if vc.newVersion {
		var err error
		before, err = LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
		if err != nil {
			return nil, err
		}
	}
	widened, err := edit.current.applyAccessUpdateTx(ctx, tx, segmentID, userID, edit.update, edit.access)
	if err != nil {
		return nil, err
	}
	if len(edit.changes.set) > 0 {
		if err := edit.changes.updateTx(ctx, tx, segmentID); err != nil {
			return nil, err
		}
	}
	var runID *string
	if vc.newVersion {
		var res segmentFollowUpVersionResult
		res, err = db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
			SegmentID:           segmentID,
			ActorUserID:         userID,
			Operation:           "manual_new_version",
			Reason:              "manual_new_version",
			Now:                 now,
			ValidFromAt:         vc.validFromAt,
			ChangeNote:          vc.note,
			Before:              before,
			EquivalenceDecision: vc.equivalenceDecision,
			Recalculate:         true,
		})
		runID = res.RecalculationRunID
	} else if len(edit.changes.set) > 0 {
		runID, err = db.updateVersionOfTodayTx(ctx, tx, segmentID, userID, now, edit.change)
	}
	if err != nil {
		return nil, err
	}
	if widened {
		if err := confirmSegmentZoneOverlapTx(ctx, tx, segmentID, userID, edit.update.PrivacyZoneConfirmed); err != nil {
			return nil, err
		}
	}
	return runID, nil
}

type parsedSegmentVersionChange struct {
	newVersion          bool
	answered            bool
	validFromAt         time.Time
	equivalenceDecision string
	note                *string
}

func parseSegmentVersionDay(day, zone string) (time.Time, error) {
	start, err := timezone.DayStart(day, zone)
	if err != nil {
		return time.Time{}, err
	}
	// Local midnight can still be in the previous UTC year.
	if start.Year() < model.EarliestMeasurementYear {
		return time.Time{}, fmt.Errorf("invalid calendar day %q", day)
	}
	return start, nil
}

func normalizeSegmentVersionNote(raw *string, field string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*raw)
	if utf8.RuneCountInString(trimmed) > maxSegmentVersionNoteRunes {
		return nil, fmt.Errorf("%w: %s must be at most %d characters", ErrSegmentValidation, field, maxSegmentVersionNoteRunes)
	}
	if trimmed == "" {
		return nil, nil
	}
	return &trimmed, nil
}

func parseSegmentVersionChange(change *model.SegmentVersionChange) (parsedSegmentVersionChange, error) {
	if change == nil {
		return parsedSegmentVersionChange{}, nil
	}
	switch change.Kind {
	case model.SegmentVersionChangeCorrection:
		if change.ValidFromDay != "" || change.TimeZone != "" || change.Comparable != nil || (change.Note != nil && strings.TrimSpace(*change.Note) != "") {
			return parsedSegmentVersionChange{}, fmt.Errorf("%w: correction does not accept valid_from_day, time_zone, comparable or note", ErrSegmentValidation)
		}
		return parsedSegmentVersionChange{answered: true}, nil
	case model.SegmentVersionChangeChangedSince:
		if change.Comparable == nil {
			return parsedSegmentVersionChange{}, fmt.Errorf("%w: version_change.comparable is required", ErrSegmentValidation)
		}
		startAt, err := parseSegmentVersionDay(change.ValidFromDay, change.TimeZone)
		if err != nil {
			return parsedSegmentVersionChange{}, fmt.Errorf("%w: %w", ErrSegmentValidation, err)
		}
		note, err := normalizeSegmentVersionNote(change.Note, "version_change.note")
		if err != nil {
			return parsedSegmentVersionChange{}, err
		}
		decision := "version_specific"
		if *change.Comparable {
			decision = "continue_group"
		}
		return parsedSegmentVersionChange{
			newVersion:          true,
			answered:            true,
			validFromAt:         startAt,
			equivalenceDecision: decision,
			note:                note,
		}, nil
	default:
		return parsedSegmentVersionChange{}, fmt.Errorf("%w: version_change.kind must be %q or %q", ErrSegmentValidation, model.SegmentVersionChangeCorrection, model.SegmentVersionChangeChangedSince)
	}
}

// updateVersionOfTodayTx gives the version of today the stored settings. When
// they decide about matching, it also creates a run over the activities in the
// period of the version and returns its ID.
func (db *DB) updateVersionOfTodayTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID string, at time.Time, change segmentChange) (*string, error) {
	period, err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID, at)
	if err != nil {
		return nil, err
	}
	if period == nil && len(change.fields) > 0 {
		return nil, errNoSegmentVersionToday
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil || !change.rules {
		return nil, err
	}
	return createSegmentRecalculationRunTx(ctx, tx, segmentID, actorUserID, uuid.NewString(), "segment corrected", period.from, period.until, "")
}

// segmentUpdateState is the stored state an update is compared with.
type segmentUpdateState struct {
	ownerID       string
	mapLift       bool
	zoneHidden    bool
	visibility    string
	accessScopeID *string
	checkpoint    bool
	terrainType   string
	climbType     string
	elevationKind string
	segmentSettings
}

// checkSettingsUpdate refuses changes that this segment or this user does not
// allow. touched is true when a setting other than name, description, terrain
// and access changes, also one without an effect.
func (s *segmentUpdateState) checkSettingsUpdate(update *model.SegmentUpdate, touched bool) error {
	if s.mapLift && (touched || s.profileChanged(update)) {
		return ErrSegmentOSMLift
	}
	if s.checkpoint && touched {
		return fmt.Errorf("%w: type, details, sports, direction and versions of a checkpoint course cannot be changed", ErrSegmentValidation)
	}
	return nil
}

func differs(requested *string, stored string) bool {
	return requested != nil && *requested != stored
}

var segmentUpdateStateColumnsSQL = `
	s.created_by, ` + ImportedLiftSQL("s") + `, s.zone_hidden_at IS NOT NULL, COALESCE(s.visibility, 'public'), s.access_scope_id,
	s.segment_type, s.segment_type_meta, s.allowed_predicates, s.bidirectional,
	s.course_kind = 'checkpoint_sequence', COALESCE(NULLIF(s.terrain_type, ''), 'standard'), COALESCE(NULLIF(s.climb_type, ''), 'standard'), s.elevation_kind`

func scanSegmentUpdateState(row pgx.Row, label string) (*segmentUpdateState, error) {
	var state segmentUpdateState
	var predicates []byte
	err := row.Scan(
		&state.ownerID, &state.mapLift, &state.zoneHidden, &state.visibility, &state.accessScopeID,
		&state.segmentType, &state.typeMeta, &predicates, &state.bidirectional,
		&state.checkpoint, &state.terrainType, &state.climbType, &state.elevationKind,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if state.predicates, err = decodeSegmentPredicates(predicates); err != nil {
		return nil, fmt.Errorf("decode segment predicates (%s): %w", label, err)
	}
	return &state, nil
}

// lockSegmentForUpdateTx locks the segment row. It returns nil when the
// segment does not exist or userID may not edit it.
func lockSegmentForUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool) (*segmentUpdateState, error) {
	return scanSegmentUpdateState(tx.QueryRow(ctx, `
		SELECT `+segmentUpdateStateColumnsSQL+`
		FROM segments s
		WHERE s.id = $1 AND ($3 OR s.created_by = $2)
		FOR UPDATE
	`, segmentID, userID, isAdmin), "load segment for update")
}

type segmentAccessUpdate struct {
	visibility    string
	accessScopeID *string
	changed       bool
}

func (s *segmentUpdateState) plannedAccessUpdate(update *model.SegmentUpdate) segmentAccessUpdate {
	visibility, accessScopeID := s.visibility, s.accessScopeID
	if update.Visibility != nil {
		visibility = strings.TrimSpace(*update.Visibility)
	}
	if update.AccessScopeID != nil {
		accessScopeID = update.AccessScopeID
	} else if visibility != "shared" {
		// Leaving shared visibility clears the stored scope. An explicitly
		// supplied value is validated, including an empty string.
		accessScopeID = nil
	}
	changed := visibility != s.visibility || !equalStringPtr(accessScopeID, s.accessScopeID)
	return segmentAccessUpdate{visibility, accessScopeID, changed}
}

// applyAccessUpdateTx changes who may see the segment and tells whether that
// may now be more people than before.
func (s *segmentUpdateState) applyAccessUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, update *model.SegmentUpdate, access segmentAccessUpdate) (bool, error) {
	visibility, accessScopeID := access.visibility, access.accessScopeID
	if !access.changed {
		// The owner keeps a segment private that a privacy zone made private.
		if s.zoneHidden && update.Visibility != nil && s.ownerID == actorID {
			return false, setSegmentAccessTx(ctx, tx, []string{segmentID}, visibility, accessScopeID)
		}
		return false, nil
	}
	if err := validateSegmentAccessScopeForOwner(ctx, tx, visibility, accessScopeID, s.ownerID); err != nil {
		return false, err
	}
	widened := visibility == "shared" && s.visibility != "public"
	return widened, setSegmentAccessTx(ctx, tx, []string{segmentID}, visibility, accessScopeID)
}

func equalStringPtr(a, b *string) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

type segmentChanges struct {
	set  []string
	args segmentQueryArgs
}

func (c *segmentChanges) assign(column string, value any) {
	c.set = append(c.set, column+" = "+c.args.bind(value))
}

// segmentMetadataChanges collects the fields that need no new version.
func segmentMetadataChanges(update *model.SegmentUpdate) segmentChanges {
	var changes segmentChanges
	if update.Name != nil {
		changes.assign("name", *update.Name)
	}
	if update.Description != nil {
		changes.assign("description", *update.Description)
	}
	if update.TerrainType != nil {
		changes.assign("terrain_type", *update.TerrainType)
	}
	if update.ClimbType != nil {
		changes.assign("climb_type", *update.ClimbType)
	}
	if update.ElevationKind != nil {
		changes.assign("elevation_kind", *update.ElevationKind)
	}
	return changes
}

// fixLapFields gives a lap course the values that every one has: it is ridden
// in either direction without a setting, and its finish is the start of its
// line. Matching uses neither field, so this needs no new version. The returned
// update leaves both alone.
func (c *segmentChanges) fixLapFields(current *segmentUpdateState, update *model.SegmentUpdate) *model.SegmentUpdate {
	fixed := *update
	fixed.Bidirectional = nil
	if current.bidirectional {
		c.assign("bidirectional", false)
	}
	stored := lapTypeMeta(current.typeMeta)
	if update.SegmentTypeMeta != nil {
		meta := lapTypeMeta(*update.SegmentTypeMeta)
		fixed.SegmentTypeMeta = &meta
	}
	if !sameSegmentTypeMeta(stored, current.typeMeta) {
		if fixed.SegmentTypeMeta == nil || sameSegmentTypeMeta(*fixed.SegmentTypeMeta, stored) {
			c.assign("segment_type_meta", stored)
		}
		current.typeMeta = stored
	}
	return &fixed
}

// addVersionedFields collects the changed fields that a version keeps or that
// describe its way, and returns the settings after the update.
func (c *segmentChanges) addVersionedFields(current *segmentUpdateState, update *model.SegmentUpdate) (segmentSettings, error) {
	next := current.segmentSettings
	if update.SegmentType != nil && *update.SegmentType != current.segmentType {
		next.segmentType = *update.SegmentType
		c.assign("segment_type", next.segmentType)
	}
	if update.SegmentTypeMeta != nil && !sameSegmentTypeMeta(*update.SegmentTypeMeta, current.typeMeta) {
		next.typeMeta = *update.SegmentTypeMeta
		c.assign("segment_type_meta", *update.SegmentTypeMeta)
	}
	if update.Bidirectional != nil && *update.Bidirectional != current.bidirectional {
		next.bidirectional = *update.Bidirectional
		c.assign("bidirectional", next.bidirectional)
	}
	if next.segmentType != current.segmentType || len(update.AllowedPredicates) > 0 {
		predicates, err := c.addPredicates(current.segmentSettings, next.segmentType, update.AllowedPredicates)
		if err != nil {
			return segmentSettings{}, err
		}
		next.predicates = predicates
	}
	return next, nil
}

// addPredicates returns the sports after the update. It distinguishes omission
// on a type change from an explicit JSON null.
func (c *segmentChanges) addPredicates(current segmentSettings, segmentType string, requested json.RawMessage) ([]sport.Predicate, error) {
	var predicates []sport.Predicate
	var err error
	if len(requested) == 0 {
		if current.predicates != nil || !segmentTypeUsesDerivedDefaultPredicates(segmentType) {
			return current.predicates, validateSegmentTypeChangePredicates(segmentType, current.predicates)
		}
		predicates, err = defaultSegmentPredicatesForType(segmentType)
	} else {
		predicates, _, err = segmentPredicatesForUpdate(segmentType, requested)
	}
	if err != nil {
		return nil, err
	}
	// An imported segment has a group and no list. The group belongs to the type,
	// so asking for all sports along with another type replaces it.
	allForNewType := predicates == nil && len(requested) > 0 && segmentType != current.segmentType
	if !allForNewType && sameSegmentPredicates(predicates, current.predicates) {
		return current.predicates, nil
	}
	raw, err := marshalSegmentPredicates(predicates)
	if err != nil {
		return nil, fmt.Errorf("marshal segment predicates: %w", err)
	}
	// Without a list the group decides, so it must not keep the former sports.
	c.assign("sport_group", segmentSportGroupFromPredicates(predicates))
	c.assign("allowed_predicates", raw)
	return predicates, nil
}

func (c segmentChanges) updateTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	query := "UPDATE segments SET " + strings.Join(c.set, ", ") + " WHERE id = " + c.args.bind(segmentID)
	if _, err := tx.Exec(ctx, query, c.args...); err != nil {
		return fmt.Errorf("update segment: %w", err)
	}
	return nil
}

// sameSegmentTypeMeta compares two objects by value; null and {} are the same.
func sameSegmentTypeMeta(a, b []byte) bool {
	var left, right map[string]any
	if len(a) > 0 && json.Unmarshal(a, &left) != nil {
		return false
	}
	if len(b) > 0 && json.Unmarshal(b, &right) != nil {
		return false
	}
	return len(left) == 0 && len(right) == 0 || reflect.DeepEqual(left, right)
}

// errNoSegmentVersionToday refuses a change of the version of today when there
// is none.
var errNoSegmentVersionToday = fmt.Errorf("%w: no version of the segment is valid today", ErrSegmentValidation)
