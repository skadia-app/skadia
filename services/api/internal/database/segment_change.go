package database

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// segmentSettings are the settings that a segment version keeps a copy of or
// that describe its way.
type segmentSettings struct {
	segmentType   string
	typeMeta      []byte
	predicates    []sport.Predicate
	bidirectional bool
}

// segmentWayDetails are the type details that describe the way. Other keys of
// segment_type_meta are stored without further effect.
var segmentWayDetails = []string{"surface", "sac_scale", "mtb_scale", "difficulty_color"}

// segmentChange says what an update means for the versions of a segment.
type segmentChange struct {
	fields []model.SegmentFieldChange
	// rules is true when a setting that decides about matching differs.
	rules bool
	// way is true when a detail about the way itself differs.
	way bool
	// ambiguous is true when only the user knows whether the stored value was
	// wrong or whether something has changed since.
	ambiguous bool
}

// classifySegmentChange is the only place that decides which changes need an
// answer, which ones affect matching and which ones describe the way.
func classifySegmentChange(current, next segmentSettings) (segmentChange, error) {
	var change segmentChange
	typeChanged := next.segmentType != current.segmentType
	if typeChanged {
		change.addRule("segment_type", current.segmentType, next.segmentType)
	}
	if !sameSegmentPredicates(current.predicates, next.predicates) {
		change.addRule("allowed_predicates", current.predicates, next.predicates)
	}
	if next.bidirectional != current.bidirectional {
		change.addRule("bidirectional", current.bidirectional, next.bidirectional)
	}
	before, err := segmentWayDetailValues(current.typeMeta)
	if err != nil {
		return segmentChange{}, err
	}
	after, err := segmentWayDetailValues(next.typeMeta)
	if err != nil {
		return segmentChange{}, err
	}
	for _, key := range segmentWayDetails {
		if before[key] == after[key] {
			continue
		}
		field := model.SegmentFieldChange{Field: key, Concerns: model.SegmentChangeConcernsWay, Old: before[key], New: after[key]}
		if after[key] == nil && typeChanged {
			// A new type drops the details that do not apply to it.
			field.Concerns = model.SegmentChangeConcernsRules
		} else {
			change.way = true
			change.ambiguous = change.ambiguous || before[key] != nil && after[key] != nil
		}
		change.fields = append(change.fields, field)
	}
	return change, nil
}

func (c *segmentChange) addRule(field string, before, after any) {
	c.fields = append(c.fields, model.SegmentFieldChange{Field: field, Concerns: model.SegmentChangeConcernsRules, Old: before, New: after})
	c.rules, c.ambiguous = true, true
}

// Reasons why a chosen version start day is rejected.
const (
	SegmentVersionStartFuture           = "future"
	SegmentVersionStartNotAfterPrevious = "not_after_previous"
	SegmentVersionStartNotBeforeEnd     = "not_before_end"
)

// SegmentVersionStartInvalidError reports that a requested version start date
// violates the timeline boundaries.
type SegmentVersionStartInvalidError struct {
	Reason string
}

func (e *SegmentVersionStartInvalidError) Error() string {
	switch e.Reason {
	case SegmentVersionStartFuture:
		return "version start date cannot be in the future"
	case SegmentVersionStartNotAfterPrevious:
		return "version start date must be after the start of the previous version"
	case SegmentVersionStartNotBeforeEnd:
		return "version start date must be before the end of the version"
	default:
		return "invalid version start date"
	}
}

// SegmentChangeKindRequiredError refuses an update until the user has said
// whether the stored values were wrong or the new ones apply from a chosen day.
type SegmentChangeKindRequiredError struct {
	Changed []model.SegmentFieldChange
	// Versions is the number of versions, of which only the one of today can be
	// corrected.
	Versions                  int
	State                     string
	ComparableDefault         bool
	CurrentVersionValidFromAt *time.Time
	VersionsReadOnly          bool
}

func (e *SegmentChangeKindRequiredError) Error() string {
	return "the kind of the segment change is required"
}

func segmentChangeKindRequiredTx(ctx context.Context, tx pgx.Tx, segmentID string, editState segmentEditState, change segmentChange) error {
	required := &SegmentChangeKindRequiredError{
		Changed:                   change.fields,
		State:                     editState.token,
		ComparableDefault:         change.comparableDefault(),
		CurrentVersionValidFromAt: editState.currentValidFromAt,
		VersionsReadOnly:          editState.readOnly,
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM segment_versions
		WHERE segment_id = $1 AND validity_basis <> 'rollback_retired'`, segmentID).Scan(&required.Versions); err != nil {
		return fmt.Errorf("count segment versions: %w", err)
	}
	return required
}

// comparableDefault says whether the follow-up question preselects "comparable"
// for this change: rule-only changes on the same way do; way changes do not.
func (c *segmentChange) comparableDefault() bool {
	return c.rules && !c.way
}

// sameSegmentPredicates ignores the order. No restriction (nil) is something
// else than a list, also than one with every sport.
func sameSegmentPredicates(a, b []sport.Predicate) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return slices.Equal(segmentPredicateKeys(a), segmentPredicateKeys(b))
}

func segmentPredicateKeys(predicates []sport.Predicate) []string {
	keys := make([]string, 0, len(predicates))
	for _, predicate := range predicates {
		key := predicate.Sport
		if predicate.SubType != nil {
			key += ":" + *predicate.SubType
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// segmentWayDetailValues returns the details in their current spelling. A
// missing, null or empty one is nil.
func segmentWayDetailValues(raw []byte) (map[string]any, error) {
	meta := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, fmt.Errorf("%w: segment_type_meta must be an object", ErrSegmentValidation)
		}
	}
	NormalizeSegmentTypeMeta(meta)
	values := make(map[string]any, len(segmentWayDetails))
	for _, key := range segmentWayDetails {
		switch value := meta[key].(type) {
		case nil:
		case string:
			if value = strings.TrimSpace(value); value != "" {
				values[key] = value
			}
		default:
			values[key] = fmt.Sprint(value)
		}
	}
	return values, nil
}

// NormalizeSegmentTypeMeta replaces labels of earlier versions by the current
// ones. It is permanent: old imports and API clients can still send them.
func NormalizeSegmentTypeMeta(meta map[string]any) {
	if surface, ok := meta["surface"].(string); ok {
		meta["surface"] = normalizeSurfaceLabel(surface)
	}
	if color, ok := meta["difficulty_color"].(string); ok {
		meta["difficulty_color"] = normalizeDifficultyColor(color)
	}
}

// normalizeSurfaceLabel maps historic German editor strings onto the new
// parent-group labels used by the Surface-taxonomy overhaul (Migration 000316).
// Modern keys and user-only sub-types pass through unchanged. Whitespace is trimmed.
//
// This helper is permanent (no sunset). Redundant normalize-cost is O(1); eliminates
// risk that third-party API clients or stale imports still write old keys and would
// otherwise hit DifficultyBadge/SurfacesBar silent-no-render paths.
func normalizeSurfaceLabel(s string) string {
	s = strings.TrimSpace(s)
	switch s {
	case "Schotter":
		return "Schotter (grob)"
	case "Erde":
		return "Naturweg"
	default:
		return s
	}
}

// normalizeDifficultyColor maps historic German difficulty-color strings to the
// canonical English keys used by DifficultyBadge and the segment leaderboard UI.
// Modern English keys and empty strings pass through unchanged. Whitespace is trimmed.
//
// This helper is permanent (no sunset) — mirrors normalizeSurfaceLabel in purpose.
func normalizeDifficultyColor(s string) string {
	s = strings.TrimSpace(s)
	switch s {
	case "blau":
		return "blue"
	case "rot":
		return "red"
	case "schwarz":
		return "black"
	default:
		return s
	}
}
