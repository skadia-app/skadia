package database

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const courseRuleColumns = `sv.segment_id, sv.id, sv.eligibility_segment_type, sv.eligibility_sport_group,
 sv.eligibility_allowed_predicates, sv.eligibility_allowed_predicates_set,
 sv.eligibility_bidirectional, sv.eligibility_visibility, sv.eligibility_elevation_kind`

type courseRule struct {
	sport.CourseEligibilityInput
	raw []byte
}

func (r *courseRule) fields() []any {
	return []any{&r.TargetID, &r.TargetVersionID, &r.SegmentType, &r.SportGroup, &r.raw, &r.AllowedPredicatesSet, &r.Bidirectional, &r.Visibility, &r.ElevationKind}
}

// A malformed rule excludes just this version. Never interpret a decode
// failure as a wildcard, or inspect a list the version marks as unset.
func (r *courseRule) decode(ctx context.Context) bool {
	r.AdapterKey, r.AdapterVersion = courseEligibilityAdapterKey, courseEligibilityAdapterVersion
	if !r.AllowedPredicatesSet {
		return true
	}
	predicates, err := decodeSegmentPredicates(r.raw)
	if err != nil {
		slog.WarnContext(ctx, "Unreadable segment eligibility rule", "version_id", r.TargetVersionID, "error", err)
		return false
	}
	r.AllowedPredicates = predicates
	return true
}

func readCourseRules(ctx context.Context, tx pgx.Tx, condition string, arg any) ([]sport.CourseEligibilityInput, error) {
	rows, err := tx.Query(ctx, `SELECT `+courseRuleColumns+` FROM segment_versions sv WHERE sv.validity_basis <> 'rollback_retired' AND `+condition, arg)
	if err != nil {
		return nil, fmt.Errorf("read version rules: %w", err)
	}
	defer rows.Close()
	var rules []sport.CourseEligibilityInput
	for rows.Next() {
		var r courseRule
		if err := rows.Scan(r.fields()...); err != nil {
			return nil, fmt.Errorf("scan version rule: %w", err)
		}
		if r.decode(ctx) {
			rules = append(rules, r.CourseEligibilityInput)
		}
	}
	return rules, rows.Err()
}

// The stored tuple may not be selectable. Modifiers change the source hash,
// but never whether a version accepts an activity.
var storedSegmentSports = sync.OnceValue(func() map[sport.Tuple]string {
	keys := make(map[sport.Tuple]string)
	for _, def := range sport.AllSports() {
		add := func(sub string) {
			key, _ := SegmentMatchBucketKey(def.SportType, sub, SegmentMatchActivityContext{})
			keys[sport.Tuple{SportType: def.SportType, SubType: sub}] = key
		}
		add("")
		for sub := range def.SubTypes {
			add(sub)
		}
	}
	return keys
})

type eligibleSport struct {
	Version string `json:"version"`
	Sport   string `json:"sport"`
	Sub     string `json:"sub"`
}

func eligibleSegmentSports(ctx context.Context, tx pgx.Tx, segmentID string) ([]eligibleSport, error) {
	rules, err := readCourseRules(ctx, tx, "sv.segment_id=$1", segmentID)
	if err != nil {
		return nil, err
	}
	pairs := make([]eligibleSport, 0)
	for _, r := range rules {
		for tuple, key := range storedSegmentSports() {
			if sport.CourseMatchesBucket(r, key) {
				pairs = append(pairs, eligibleSport{r.TargetVersionID, tuple.SportType, tuple.SubType})
			}
		}
	}
	return pairs, nil
}

// LiftEligibility carries the provenance for every ride, including rides
// that do not qualify for a course match and therefore have no source hash.
type LiftEligibility struct {
	BucketKey     string
	PolicyKey     string
	PolicyVersion int
	SourceHashes  map[string]string
}

// HashesFor keeps the order of the effort batch, including repeated versions.
func (e LiftEligibility) HashesFor(versionIDs []string) []string {
	hashes := make([]string, len(versionIDs))
	for i, id := range versionIDs {
		hashes[i] = e.SourceHashes[id]
	}
	return hashes
}

func LoadLiftEligibilityTx(ctx context.Context, tx pgx.Tx, userID, activityID string, versionIDs []string) (LiftEligibility, error) {
	var kind, sub string
	var state SegmentMatchActivityContext
	var result LiftEligibility
	if err := tx.QueryRow(ctx, `SELECT sport_type,COALESCE(sub_type,''),COALESCE(is_indoor,false),COALESCE(is_virtual,false),COALESCE(is_electric,false)
		FROM activities WHERE id=$1 AND user_id=$2`, activityID, userID).Scan(&kind, &sub, &state.IsIndoor, &state.IsVirtual, &state.IsElectric); err != nil {
		return result, fmt.Errorf("read lift activity: %w", err)
	}
	result.BucketKey, _ = SegmentMatchBucketKey(kind, sub, state)
	result.PolicyKey, result.PolicyVersion = sport.CourseEligibilityPolicyKey, sport.CourseEligibilityPolicyVersion
	rules, err := readCourseRules(ctx, tx, "sv.id=ANY($1::uuid[])", versionIDs)
	if err != nil {
		return result, err
	}
	result.SourceHashes = make(map[string]string, len(rules))
	for _, r := range rules {
		result.SourceHashes[r.TargetVersionID] = sport.CourseEligibilityForBucket(r, result.BucketKey).SourceHash
	}
	return result, nil
}
