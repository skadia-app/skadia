package database

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// liftAdvisoryLockNs is the high half of the key of the per-activity lift
// lock; the 32-bit FNV-1a hash of the activity ID is the low half. The value
// 0x4C494654 spells "LIFT" in ASCII.
const liftAdvisoryLockNs int64 = 0x4C494654

func liftAdvisoryLockKey(activityID string) int64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(activityID))
	return (liftAdvisoryLockNs << 32) | int64(h.Sum32())
}

// TryLiftLock takes the session-level lock that keeps the lift enrichment
// runs of an activity and the insert of a single candidate apart: the
// enrichment holds it for its whole run, the insert for its statement. Other
// writers of lift candidates, such as the review actions of the user and
// deletions, do not take it.
//
// It tries again for up to within and returns nil without an error when a
// session still holds the lock after that; without a within it tries once.
// With a within, that session can be one of the caller's own attempts that
// the limit cut off (dbutil.TrySessionLockWithin), so the caller may do
// without the lock although no other writer runs. The caller must call
// Unlock on a returned lock.
func (db *DB) TryLiftLock(ctx context.Context, activityID string, within time.Duration) (*dbutil.SessionLock, error) {
	key, name := liftAdvisoryLockKey(activityID), "lifts of activity "+activityID
	if within <= 0 {
		return dbutil.TrySessionLock(ctx, db.Pool, key, name)
	}
	return dbutil.TrySessionLockWithin(ctx, db.Pool, key, name,
		dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Second, Limit: within})
}

// GetLiftDetectionOverride returns the per-activity override pointers for
// lift detection. Returns (nil, nil, nil) when both DB columns are NULL.
// Caller must have verified ownership before calling.
func (db *DB) GetLiftDetectionOverride(ctx context.Context, activityID string) (osm, heuristic *bool, err error) {
	err = db.Pool.QueryRow(ctx,
		`SELECT lift_detection_osm_override, lift_detection_heuristic_override FROM activities WHERE id = $1`,
		activityID,
	).Scan(&osm, &heuristic)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return osm, heuristic, err
}

// SetLiftDetectionOverride writes the provided override values for an activity.
// Each pointer is applied independently: nil means "leave that column unchanged",
// non-nil means "write this value". A single UPDATE with COALESCE is used for
// atomicity — both columns are resolved in one statement.
//
// F2: scope by user_id as defence-in-depth — even though the handler verifies
// activity ownership before calling this, an explicit user_id check on the
// UPDATE prevents a TOCTOU race or future caller from mutating another user's
// row. F18: an extra IS DISTINCT FROM clause skips no-op UPDATEs (PUT with the
// already-stored values), which would otherwise dirty WAL and cache lines for
// nothing. Returns the number of rows actually updated.
func (db *DB) SetLiftDetectionOverride(ctx context.Context, userID, activityID string, osm, heuristic *bool) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activities
		SET
			lift_detection_osm_override       = COALESCE($3, lift_detection_osm_override),
			lift_detection_heuristic_override = COALESCE($4, lift_detection_heuristic_override)
		WHERE id = $1
		  AND user_id = $2
		  AND (
		        lift_detection_osm_override       IS DISTINCT FROM COALESCE($3, lift_detection_osm_override)
		     OR lift_detection_heuristic_override IS DISTINCT FROM COALESCE($4, lift_detection_heuristic_override)
		  )
	`, activityID, userID, osm, heuristic)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ResetLiftDetectionOverride sets both per-activity override columns to NULL,
// causing the pipeline to fall back to the user-level settings.
//
// F2: scoped by user_id (see SetLiftDetectionOverride note).
func (db *DB) ResetLiftDetectionOverride(ctx context.Context, userID, activityID string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities
		SET lift_detection_osm_override = NULL, lift_detection_heuristic_override = NULL
		WHERE id = $1 AND user_id = $2
	`, activityID, userID)
	return err
}

// HasRunningLiftRecomputeJob reports whether a lift_recompute job with
// status IN ('running','queued') already exists for the given (userID,
// activityID) pair. Counting 'queued' is required because
// idx_bg_jobs_one_lift_recompute covers both states — the check must agree,
// otherwise a queued-but-not-yet-started job would slip past the 409 guard and
// then fail at InsertBackgroundJob with a unique_violation we'd have to
// translate back.
// Returns (true, &jobID, nil) when found; (false, nil, nil) when not found.
func (db *DB) HasRunningLiftRecomputeJob(ctx context.Context, userID, activityID string) (bool, *string, error) {
	var jobID string
	err := db.Pool.QueryRow(ctx, `
		SELECT id FROM background_jobs
		WHERE user_id = $1
		  AND entity_id = $2
		  AND job_type = 'lift_recompute'
		  AND status IN ('running', 'queued')
		LIMIT 1
	`, userID, activityID).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, &jobID, nil
}

// HeuristicCandidateInput carries the fields needed for one heuristic lift
// candidate insert. Used by InsertHeuristicCandidateIfNotRejected.
//
// DescentM and DistanceM are stored as nullable DOUBLE PRECISION in the DB.
// F25 fix: passing zero stores 0 — NOT NULL — because the SQL binds the
// Go float64 value directly without a NULLIF wrapper. This matches the
// legacy insert path and is the intended behaviour: callers that
// genuinely have no descent/distance data should not pass this struct
// (or future callers can switch the fields to *float64 and add explicit
// nil-handling at the SQL site if NULL semantics are needed). A zero
// reading and an unknown reading are aggregated identically by the
// downstream recompute SUM, so the distinction is currently moot.
type HeuristicCandidateInput struct {
	StartedAt  time.Time
	EndedAt    time.Time
	DurationS  int
	AscentM    float64
	DescentM   float64
	DistanceM  float64
	Confidence string
}

// InsertHeuristicCandidateIfNotRejected inserts a heuristic candidate unless a
// rejected row already exists whose boundaries are within ±5 s of the new
// candidate's boundaries. The check uses per-boundary deltas rather than
// broad interval overlap — a candidate whose window merely overlaps a rejected
// one but has moved by more than 5 s on either edge is treated as a distinct
// detection and is not suppressed.
//
// The check and insert are collapsed into a single INSERT ... WHERE NOT EXISTS
// statement so there is no window for a concurrent reject to land between them.
//
// Returns true if a row was inserted, false if it was suppressed (matching
// rejected row) or already present (ON CONFLICT). Does not call
// recomputeLiftStats — callers are responsible for triggering recompute after
// all candidates for an activity have been processed.
//
// Symmetric reject-filter (paired with IsRejectedAnySourceInWindow): the
// NOT EXISTS sub-query here checks `rejected_by_user = true` WITHOUT a
// source filter, so a rejected row of either source ('osm' or 'heuristic')
// blocks a fresh heuristic re-insert in the same window. The OSM-snap path
// applies the same source-agnostic predicate via IsRejectedAnySourceInWindow
// inside the audit-row insert (insertAuditCandidate). The two predicates
// together encode a single rule: once a user soft-rejects a lift candidate
// at a window, no future detection — heuristic or OSM, in that window —
// re-creates it.
//
// The source-agnostic check also prevents an audit-row upsert from changing
// a rejected heuristic row to source='osm' while retaining rejected_by_user.
// Soft-rejections persist across re-enrichment and OSM data imports,
// regardless of which detection source surfaces the lift again.
func (db *DB) InsertHeuristicCandidateIfNotRejected(
	ctx context.Context,
	userID, activityID string,
	in HeuristicCandidateInput,
) (bool, error) {
	// Serialize concurrent inserts on the same activity. The single
	// INSERT ... WHERE NOT EXISTS
	// statement is atomic against a stable rejected row (covered by the
	// existing TestInsertHeuristicCandidateIfNotRejected_… atomicity test),
	// but two concurrent INSERT statements with shifted started_at within the
	// ±5 s tolerance can BOTH observe "no rejected row exists yet" — neither
	// of those two inserts is a rejected row, so the WHERE NOT EXISTS guard
	// against rejects does not catch them. Without this lock both rows would
	// land. The advisory lock funnels these calls into single-file order so
	// that follow-up reject-and-reinsert sequences cannot interleave either.
	//
	// The lift enrichment of the same activity holds the same lock for its
	// whole run (TryLiftLock), so it keeps these inserts out and they keep
	// it out.
	//
	// The lock is held only for one INSERT, so another insert frees it within
	// a moment and a short wait is enough. When the lock is still held after
	// it, as a rule another writer is producing the rows of this activity
	// (TryLiftLock names the exception): that is a skipped insert,
	// (false, nil), not a failure.
	const lockWait = 100 * time.Millisecond
	lock, err := db.TryLiftLock(ctx, activityID, lockWait)
	if err != nil {
		return false, fmt.Errorf("insert heuristic candidate: %w", err)
	}
	if lock == nil {
		slog.Info("InsertHeuristicCandidateIfNotRejected: another worker holds the lift advisory lock, skipping",
			"activity_id", activityID,
			"limit", lockWait)
		return false, nil
	}
	defer lock.Unlock()

	// Single atomic statement: insert only when no rejected row with boundaries
	// within ±5 s exists. The interval literals avoid pgx type-inference issues
	// with make_interval(secs => $N) that appeared in soft-reject.
	//
	// Run on the connection of the lock: the INSERT fails when the session
	// of the lock is gone, instead of writing without it.
	tag, err := lock.Conn().Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			 confidence, confirmed, source)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, false, 'heuristic'
		WHERE EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $9)
		  AND NOT EXISTS (
			SELECT 1 FROM activity_lift_candidates rej
			WHERE rej.activity_id = $1
			  AND rej.rejected_by_user = true
			  AND `+SameLiftSQL("rej", "$2::timestamptz", "$3::timestamptz")+`
		  )
		ON CONFLICT (activity_id, started_at) DO NOTHING
	`, activityID, in.StartedAt, in.EndedAt, in.DurationS,
		in.AscentM, in.DescentM, in.DistanceM, in.Confidence, userID)
	if err != nil {
		return false, fmt.Errorf("insert heuristic candidate: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// IsOSMRejectedInWindow reports whether a soft-rejected audit-row scoped
// to source='osm' covers the given [startedAt, endedAt] window with both
// per-boundary deltas ≤ 5 s. The OSM-snap pipeline calls this as an early
// exit before doing the relatively expensive segment_effort INSERT, so a
// previously rejected OSM row short-circuits the snap path.
//
// The boundary-delta tolerance mirrors InsertHeuristicCandidateIfNotRejected
// (Slot-2 F4): a re-detection that has shifted by more than 5 s on either
// edge is treated as a distinct lift and is not suppressed.
//
// Source-scoped helper, NOT the symmetric contract: this function only
// reports source='osm' rejected rows. The full symmetric "any rejected row
// blocks any future detection in window" contract is enforced inside
// insertAuditCandidate (lift_enrich.go) via IsRejectedAnySourceInWindow —
// see the comment block above InsertHeuristicCandidateIfNotRejected for
// the rationale and the user-decision anchor.
func (db *DB) IsOSMRejectedInWindow(ctx context.Context, activityID string, startedAt, endedAt time.Time) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_lift_candidates
			WHERE activity_id = $1
			  AND source = 'osm'
			  AND rejected_by_user = true
			  AND `+SameLiftSQL("activity_lift_candidates", "$2::timestamptz", "$3::timestamptz")+`
		)`, activityID, startedAt, endedAt).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check rejected OSM window: %w", err)
	}
	return exists, nil
}

// IsRejectedAnySourceInWindow reports whether ANY soft-rejected audit-row
// (regardless of source) covers the given [startedAt, endedAt] window with
// both per-boundary deltas ≤ 5 s. Used by insertAuditCandidate to enforce
// the symmetric reject contract: once a user soft-rejects a candidate at a
// window, no future detection — heuristic or OSM — re-creates it.
//
// Why a separate helper from IsOSMRejectedInWindow: the OSM-snap pipeline
// uses IsOSMRejectedInWindow as a cheap early-exit (skip the segment_effort
// INSERT when an OSM-rejected row already exists). The full symmetric check
// also covers heuristic-rejected rows, but is only consulted at the audit-row
// insert site where the ON CONFLICT (activity_id, started_at) DO UPDATE
// would otherwise silently flip a rejected heuristic row's source to 'osm'
// while retaining its rejection.
func (db *DB) IsRejectedAnySourceInWindow(ctx context.Context, activityID string, startedAt, endedAt time.Time) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_lift_candidates
			WHERE activity_id = $1
			  AND rejected_by_user = true
			  AND `+SameLiftSQL("activity_lift_candidates", "$2::timestamptz", "$3::timestamptz")+`
		)`, activityID, startedAt, endedAt).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check rejected window (any source): %w", err)
	}
	return exists, nil
}

// SameLiftSQL returns the condition that lift, an alias with started_at and
// ended_at, is the lift from startedAt to endedAt, both SQL expressions. The
// detection does not find the same second again after every change.
func SameLiftSQL(lift, startedAt, endedAt string) string {
	return `ABS(EXTRACT(EPOCH FROM ` + lift + `.started_at - ` + startedAt + `)) <= 5
			  AND ABS(EXTRACT(EPOCH FROM ` + lift + `.ended_at - ` + endedAt + `)) <= 5`
}
