package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ErrSegmentMatchOutdated reports that the activity or a segment changed after
// the efforts were matched. Nothing was stored; match again.
var ErrSegmentMatchOutdated = errors.New("the activity or a segment changed while matching")

// SegmentMatchScope names the efforts that a match replaces.
type SegmentMatchScope struct {
	ActivityID string
	UserID     string
	SegmentIDs []string // nil: all segments
	// IncludeHidden also takes segments that the user may not see. The access
	// is then checked when the result is stored.
	IncludeHidden bool
}

// SegmentMatchBasis is everything a match depends on, read before the match and
// once more before its result is stored. The stored points are represented by
// the revision that every change of them raises.
type SegmentMatchBasis struct {
	Activity    SegmentMatchActivity
	BucketKey   string // empty: no segment takes the activity
	Courses     []CandidateSegment
	Checkpoints []CheckpointCandidateSegment
}

// SegmentMatchActivity holds the values of an activity that efforts take over
// or that decide how its points are read.
type SegmentMatchActivity struct {
	SportType string
	SubType   string
	SegmentMatchActivityContext
	GearID     *string
	StartedAt  time.Time
	StreamsRev int64
	Streams    model.EffectiveStreamSources
}

// SegmentMatch is the result of matching an activity against segments.
type SegmentMatch struct {
	Basis             *SegmentMatchBasis
	Efforts           []*model.SegmentEffort
	CheckpointEfforts []model.CheckpointMatchedEffort
}

// SegmentMatchBucketKey returns the trait bucket that decides which segments
// take an activity. It is false for an activity that no segment takes.
func SegmentMatchBucketKey(sportType, subType string, modifiers SegmentMatchActivityContext) (string, bool) {
	return sport.ActivityTraitBucketKeyForActivityLegacyCandidate(sportType, subType, sport.ActivityModifierState{
		IsIndoor:   modifiers.IsIndoor,
		IsVirtual:  modifiers.IsVirtual,
		IsElectric: modifiers.IsElectric,
	})
}

// LoadSegmentMatchBasis reads what a match depends on, or nil if the activity
// does not exist.
func LoadSegmentMatchBasis(ctx context.Context, q Querier, scope SegmentMatchScope) (*SegmentMatchBasis, error) {
	activity, err := loadSegmentMatchActivity(ctx, q, scope.ActivityID, scope.UserID)
	if err != nil || activity == nil {
		return nil, err
	}
	basis := &SegmentMatchBasis{Activity: *activity}
	var ok bool
	if basis.BucketKey, ok = SegmentMatchBucketKey(activity.SportType, activity.SubType, activity.SegmentMatchActivityContext); !ok {
		basis.BucketKey = ""
		return basis, nil
	}
	if basis.Courses, err = GetSpatialCandidateSegments(ctx, q, scope, basis.BucketKey, activity.StartedAt); err != nil {
		return nil, err
	}
	if basis.Checkpoints, err = GetCheckpointCandidateSegments(ctx, q, scope, basis.BucketKey, activity.StartedAt); err != nil {
		return nil, err
	}
	return basis, nil
}

func loadSegmentMatchActivity(ctx context.Context, q Querier, activityID, userID string) (*SegmentMatchActivity, error) {
	var a SegmentMatchActivity
	err := q.QueryRow(ctx, `
		SELECT COALESCE(sport_type, ''), COALESCE(sub_type, ''),
		       COALESCE(is_indoor, false), COALESCE(is_virtual, false), COALESCE(is_electric, false),
		       `+primaryGearIDSQL("activities.id")+`, started_at, streams_rev
		FROM activities
		WHERE id = $1 AND user_id = $2`, activityID, userID).Scan(&a.SportType, &a.SubType, &a.IsIndoor, &a.IsVirtual, &a.IsElectric,
		&a.GearID, &a.StartedAt, &a.StreamsRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load activity for segment matching: %w", err)
	}
	sources, err := LoadEffectiveStreamSources(ctx, q, []string{activityID})
	if err != nil {
		return nil, err
	}
	a.Streams = sources[activityID]
	return &a, nil
}

// segmentIDs returns the candidates in the order of their ids.
func (b *SegmentMatchBasis) segmentIDs() []string {
	ids := make([]string, 0, len(b.Courses)+len(b.Checkpoints))
	for _, c := range b.Courses {
		ids = append(ids, c.SegmentID)
	}
	for _, c := range b.Checkpoints {
		ids = append(ids, c.SegmentID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// StoreSegmentMatch replaces the current efforts of the scope by those of the
// match, on the candidates and wherever else the activity has efforts. With a
// claim it also ends the claimed activity of a recalculation run. It returns
// the segments whose efforts were replaced. If the user may not see the segment
// of the claim at the moment, the efforts stay and the activity is skipped: a
// recalculation is no reason to lose them.
//
// Locks are taken in the order that everything storing efforts of an activity
// keeps: the activity, the privacy zones of the user and the efforts of the
// activity as a whole, the segments, the run, the single efforts. A change of
// the activity or of a course is then either stored already and noticed here,
// or waits and causes its own match afterwards.
func (db *DB) StoreSegmentMatch(ctx context.Context, scope SegmentMatchScope, match *SegmentMatch, claim *SegmentRecalculationActivityClaim) ([]string, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin segment match: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	segmentIDs, err := lockSegmentMatchTx(ctx, tx, scope, match.Basis)
	if err != nil {
		return nil, err
	}
	if claim != nil {
		skipped, err := db.checkMatchClaim(ctx, tx, scope, *claim)
		if err != nil {
			return nil, err
		}
		if skipped {
			if err := tx.Commit(ctx); err != nil {
				return nil, fmt.Errorf("commit skipped segment recalculation activity: %w", err)
			}
			return nil, nil
		}
	}

	current, err := LoadSegmentMatchBasis(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, nil // the activity is gone, and its efforts with it
	}
	if !reflect.DeepEqual(match.Basis, current) {
		return nil, ErrSegmentMatchOutdated
	}

	var runID *string
	if claim != nil {
		runID = &claim.RunID
	}
	result, err := SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx, tx, scope.ActivityID, scope.UserID, segmentIDs, match.Efforts, match.CheckpointEfforts, runID)
	if err != nil {
		return nil, err
	}
	if claim != nil {
		if err := dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(ctx context.Context) error {
			return endSegmentRecalculationActivityTx(ctx, tx, *claim, segmentRecalculationOutcome{status: "completed", efforts: result})
		}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit segment match: %w", err)
	}
	return segmentIDs, nil
}

func (db *DB) checkMatchClaim(ctx context.Context, tx pgx.Tx, scope SegmentMatchScope, claim SegmentRecalculationActivityClaim) (bool, error) {
	if db.Accounts.Enabled() && (scope.UserID != claim.UserID || scope.ActivityID != claim.ActivityID || len(scope.SegmentIDs) != 1 || scope.SegmentIDs[0] != claim.SegmentID) {
		return false, db.Accounts.WorkConflict()
	}
	var skipped bool
	err := dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(ctx context.Context) error {
		var checkErr error
		skipped, checkErr = checkSegmentMatchClaimTx(ctx, tx, claim)
		return checkErr
	})
	return skipped, err
}

// lockSegmentMatchTx takes the locks of StoreSegmentMatch before the run and
// returns the segments whose efforts are replaced.
func lockSegmentMatchTx(ctx context.Context, tx pgx.Tx, scope SegmentMatchScope, basis *SegmentMatchBasis) ([]string, error) {
	if err := LockSegmentEffortReplacementTx(ctx, tx, scope.ActivityID, scope.UserID); err != nil {
		return nil, err
	}
	segmentIDs, err := affectedSegmentIDs(ctx, tx, scope.ActivityID, false)
	if err != nil {
		return nil, err
	}
	if scope.SegmentIDs != nil {
		segmentIDs = slices.DeleteFunc(segmentIDs, func(id string) bool { return !slices.Contains(scope.SegmentIDs, id) })
	}
	segmentIDs = append(segmentIDs, basis.segmentIDs()...)
	slices.Sort(segmentIDs)
	segmentIDs = slices.Compact(segmentIDs)
	return segmentIDs, lockSegmentsOfEffortsTx(ctx, tx, segmentIDs)
}

// checkSegmentMatchClaimTx locks the claimed activity of a run. If the run has
// ended or the user may not see the segment, it ends the activity as skipped and
// returns true.
func checkSegmentMatchClaimTx(ctx context.Context, tx pgx.Tx, claim SegmentRecalculationActivityClaim) (skipped bool, err error) {
	unfinished, err := lockSegmentRecalculationActivityTx(ctx, tx, claim)
	if err != nil {
		return false, err
	}
	reason := segmentRecalculationSkipRunEnded
	if unfinished {
		visible, err := StoredRuleSegment(tx)(ctx, claim.UserID, claim.SegmentID)
		if err != nil {
			return false, fmt.Errorf("check access to a recalculated segment: %w", err)
		}
		if visible {
			return false, nil
		}
		reason = segmentRecalculationSkipNotVisible
	}
	return true, endSegmentRecalculationActivityTx(ctx, tx, claim, segmentRecalculationOutcome{status: "skipped", errorCode: reason})
}

// lockSegmentsOfEffortsTx keeps the segments from being deleted and their
// courses from being edited while their efforts are replaced. Changes of the
// visibility do not wait for it. Storing an effort needs this lock in any case;
// taking it for all segments at once keeps the order of their ids.
func lockSegmentsOfEffortsTx(ctx context.Context, tx pgx.Tx, segmentIDs []string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM segments WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, segmentIDs); err != nil {
		return fmt.Errorf("lock segments of efforts: %w", err)
	}
	return nil
}
