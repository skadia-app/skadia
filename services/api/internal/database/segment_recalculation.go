package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type SegmentRecalculationScope struct {
	SegmentID      string
	Audience       SegmentRecalculationAudience
	OperationID    string
	FromAt         *time.Time
	UntilAt        *time.Time
	IdempotencyKey string
	// ExtraVersionID adds every activity with an active effort on that version
	// (even before FromAt) to the run if its user is in Audience, and locks all
	// activities with active efforts on that version in ID order with FOR KEY SHARE.
	ExtraVersionID string
}

// SegmentRecalculationAudience says whose activities a run recalculates: those
// of SegmentViewers or of SegmentUser. A scope without it is refused.
type SegmentRecalculationAudience struct {
	key    string
	userID *string
}

// SegmentViewers are all users whose activities are matched against the segment
// when the run is created.
var SegmentViewers = SegmentRecalculationAudience{key: "viewers"}

// SegmentUser is a single user, who has to be allowed to see the segment.
func SegmentUser(userID string) SegmentRecalculationAudience {
	return SegmentRecalculationAudience{key: "user", userID: &userID}
}

// scopeKey is the part of the audience in the key of a run. It names a user by
// a hash that differs between segments, because the run outlives the account.
func (a SegmentRecalculationAudience) scopeKey(segmentID string) string {
	if a.userID == nil {
		return a.key
	}
	return a.key + ":" + stableOperationHash("segment-recalculation-audience", segmentID, *a.userID)
}

type SegmentEffortSupersedeResult struct {
	Superseded int
	Inserted   int
}

type SegmentRecalculationActivityClaim struct {
	RunID      string
	SegmentID  string
	ActivityID string
	UserID     string
	ClaimToken string
	// GiveUp says that earlier claims of the activity expired too often. It
	// ends as failed, because matching it may be what stops the processes.
	GiveUp bool
}

// segmentRecalculationMaxAttempts is the number of expired claims after which an
// activity is given up. Released claims do not count.
const segmentRecalculationMaxAttempts = 3

type supersededEffortRef struct {
	id               string
	matchIdentityKey string
	startedAt        time.Time
}

func (db *DB) SeedSegmentRecalculationRun(ctx context.Context, actorUserID string, scope SegmentRecalculationScope, reason string, metadata map[string]any) (string, int, error) {
	if strings.TrimSpace(scope.SegmentID) == "" {
		return "", 0, fmt.Errorf("%w: segment_id is required", ErrSegmentValidation)
	}
	if strings.TrimSpace(scope.OperationID) == "" {
		return "", 0, fmt.Errorf("%w: operation_id is required", ErrSegmentValidation)
	}
	if scope.UntilAt != nil && scope.FromAt != nil && !scope.UntilAt.After(*scope.FromAt) {
		return "", 0, fmt.Errorf("%w: recalculation interval must be empty or increasing", ErrSegmentValidation)
	}
	if strings.TrimSpace(reason) == "" {
		reason = "segment recalculation"
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return "", 0, fmt.Errorf("marshal recalculation metadata: %w", err)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("begin segment recalculation seed: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	idempotencyKey := strings.TrimSpace(scope.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = segmentRecalculationOperationKey(scope, reason)
		runID, total, err := pendingSegmentRecalculationRunTx(ctx, tx, scope, reason)
		if err != nil || runID != "" {
			return runID, total, err
		}
	}
	runID, total, err := seedSegmentRecalculationRunTx(ctx, tx, actorUserID, scope, reason, idempotencyKey, metadataJSON)
	if err != nil {
		return "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", 0, fmt.Errorf("commit segment recalculation seed: %w", err)
	}
	return runID, total, nil
}

// lockSegmentRecalculationSeedTx lets one request at a time look for or create
// a run of the segment. It locks the segment itself, like every step that
// changes the segment and asks for a recalculation at its end. Imported lifts
// are refused, also while an older run of theirs is unfinished.
func lockSegmentRecalculationSeedTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	var importedLift bool
	err := tx.QueryRow(ctx, `SELECT `+ImportedLiftSQL("segments")+` FROM segments WHERE id = $1 FOR UPDATE`, segmentID).Scan(&importedLift)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSegmentNotFound
	}
	if err != nil {
		return fmt.Errorf("lock segment for its recalculation: %w", err)
	}
	if importedLift {
		return ErrSegmentOSMLift
	}
	return nil
}

// pendingSegmentRecalculationRunTx returns the run that is still going to do
// what is requested, or an empty ID. A run that only has to be finished no
// longer matches any activity.
func pendingSegmentRecalculationRunTx(ctx context.Context, tx pgx.Tx, scope SegmentRecalculationScope, reason string) (string, int, error) {
	if err := lockSegmentRecalculationSeedTx(ctx, tx, scope.SegmentID); err != nil {
		return "", 0, err
	}
	return compareRun(ctx, tx, func(ctx context.Context) (string, int, error) {
		return scanSegmentRecalculationRun(tx.QueryRow(ctx, `
		SELECT id, total_activities
		FROM segment_recalculation_runs r
		WHERE segment_id = $1
		  AND status IN ('queued', 'running')
		  AND starts_with(idempotency_key, $2)
		  AND `+openSegmentRecalculationSQL("r.id")+`
		LIMIT 1`, scope.SegmentID, segmentRecalculationScopeKey(scope, reason)))
	})
}

// The caller has locked the visible segment. Run membership and totals
// include activities of all eligible accounts.
func compareRun(ctx context.Context, tx pgx.Tx, fn func(context.Context) (string, int, error)) (string, int, error) {
	var id string
	var total int
	err := dbaccount.InSystem(ctx, tx, dbaccount.Compare, func(ctx context.Context) error {
		var err error
		id, total, err = fn(ctx)
		return err
	})
	return id, total, err
}

// segmentRecalculationRunByKeyTx returns the run that an earlier request with
// this key created, or an empty ID.
func segmentRecalculationRunByKeyTx(ctx context.Context, tx pgx.Tx, idempotencyKey string) (string, int, error) {
	return scanSegmentRecalculationRun(tx.QueryRow(ctx, `
		SELECT id, total_activities
		FROM segment_recalculation_runs
		WHERE idempotency_key = $1`, idempotencyKey))
}

func scanSegmentRecalculationRun(row pgx.Row) (string, int, error) {
	var runID string
	var total int
	if err := row.Scan(&runID, &total); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", 0, nil
		}
		return "", 0, fmt.Errorf("lookup existing segment recalculation run: %w", err)
	}
	return runID, total, nil
}

// seedSegmentRecalculationRunTx creates a run beside unfinished ones of the
// segment. All of them end with the stored state, because efforts are stored
// only for the state they were measured on. A request repeated with the same key
// gets its first run back.
func seedSegmentRecalculationRunTx(ctx context.Context, tx pgx.Tx, actorUserID string, scope SegmentRecalculationScope, reason, idempotencyKey string, metadataJSON []byte) (string, int, error) {
	if scope.Audience.key == "" {
		return "", 0, fmt.Errorf("%w: the audience of a recalculation is required", ErrSegmentValidation)
	}
	if err := lockSegmentRecalculationSeedTx(ctx, tx, scope.SegmentID); err != nil {
		return "", 0, err
	}
	return compareRun(ctx, tx, func(ctx context.Context) (string, int, error) {
		return insertSegmentRun(ctx, tx, actorUserID, scope, reason, idempotencyKey, metadataJSON)
	})
}

func insertSegmentRun(ctx context.Context, tx pgx.Tx, actorUserID string, scope SegmentRecalculationScope, reason, idempotencyKey string, metadataJSON []byte) (string, int, error) {
	if runID, total, err := segmentRecalculationRunByKeyTx(ctx, tx, idempotencyKey); err != nil || runID != "" {
		return runID, total, err
	}

	runID := stableUUID("segment-recalculation-run", scope.SegmentID, idempotencyKey).String()
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_recalculation_runs (
			id, segment_id, actor_user_id, operation_key_hash, idempotency_key,
			generation, reason, requested_from_at, requested_until_at, metadata
		)
		VALUES ($1, $2, $3, $4, $5,
		        -- Server processes of an earlier version give up runs whose
		        -- generation is not the one of the segment.
		        COALESCE((SELECT generation FROM segment_recalculation_segment_state WHERE segment_id = $2), 0),
		        $6, $7, $8,
		        COALESCE($9::jsonb, '{}'::jsonb) || jsonb_build_object('`+segmentRunOwnActivitiesKey+`', COALESCE(
		            $10::uuid = $3::uuid,
		            (SELECT visibility = 'private' AND created_by = $3::uuid FROM segments WHERE id = $2),
		            false)))
	`, runID, scope.SegmentID, actorUserID, stableOperationHash(scope.OperationID, "operation"), idempotencyKey, reason, scope.FromAt, scope.UntilAt, metadataJSON, scope.Audience.userID); err != nil {
		return "", 0, fmt.Errorf("insert segment recalculation run: %w", err)
	}

	if _, err := tx.Exec(ctx, seedSegmentRecalculationActivitiesSQL, runID, scope.SegmentID, scope.FromAt, scope.UntilAt, scope.Audience.userID, nullableString(scope.ExtraVersionID)); err != nil {
		return "", 0, fmt.Errorf("seed segment recalculation activities: %w", err)
	}
	var total int
	if err := tx.QueryRow(ctx, `
		UPDATE segment_recalculation_runs
		SET total_activities = (
			SELECT count(*)
			FROM segment_recalculation_run_activities
			WHERE run_id = $1
		)
		WHERE id = $1
		RETURNING total_activities
	`, runID).Scan(&total); err != nil {
		return "", 0, fmt.Errorf("update segment recalculation activity count: %w", err)
	}
	if total == 0 {
		// Runs in a job list that may cover the activities of others take their
		// turn like all others, see ClaimEmptySegmentRecalculation.
		if _, err := tx.Exec(ctx, `
			UPDATE segment_recalculation_runs
			SET status = 'completed',
			    completed_at = NOW()
			WHERE id = $1
			  AND ((metadata->>'visibility' = 'user_visible') IS NOT TRUE OR `+ownActivitiesOnlySQL("segment_recalculation_runs")+`)
		`, runID); err != nil {
			return "", 0, fmt.Errorf("complete empty segment recalculation run: %w", err)
		}
	}
	return runID, total, nil
}

// segmentRecalculationOperationKey identifies the run of one request. A later
// request gets a run of its own, also when it covers the same scope.
func segmentRecalculationOperationKey(scope SegmentRecalculationScope, reason string) string {
	return segmentRecalculationScopeKey(scope, reason) + stableOperationHash(scope.OperationID, "operation")
}

// segmentRecalculationScopeKey is the common start of the keys of all runs
// that recalculate the same.
func segmentRecalculationScopeKey(scope SegmentRecalculationScope, reason string) string {
	from := "unbounded"
	if scope.FromAt != nil {
		from = scope.FromAt.UTC().Format(time.RFC3339Nano)
	}
	until := "unbounded"
	if scope.UntilAt != nil {
		until = scope.UntilAt.UTC().Format(time.RFC3339Nano)
	}
	return "segment:" + scope.SegmentID +
		":reason:" + segmentRecalculationReasonClass(reason) +
		":audience:" + scope.Audience.scopeKey(scope.SegmentID) +
		":from:" + from +
		":until:" + until +
		":policy:segment_recalculation_v1" +
		":operation:"
}

func segmentRecalculationReasonClass(reason string) string {
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "" {
		return "segment_recalculation"
	}
	var b strings.Builder
	b.Grow(len(reason))
	lastUnderscore := false
	for _, r := range reason {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	normalized := strings.Trim(b.String(), "_")
	if normalized == "" {
		return "segment_recalculation"
	}
	return normalized
}

// seedSegmentRecalculationActivitiesSQL adds the activities to a run that can
// have efforts on the segment or have some already. The access of a single user
// ($5) is checked when the efforts are stored. The efforts of those who may not
// see the segment stay as they are. When $6 is set, every activity with an
// active effort on that version is included for users in audience even before
// $3, and every affected activity (including non-viewers with active efforts on
// $6) is locked once in ID order with FOR KEY SHARE before inserting run rows.
var seedSegmentRecalculationActivitiesSQL = `
WITH audience AS MATERIALIZED (
    SELECT $5::uuid AS user_id
    WHERE $5::uuid IS NOT NULL
    UNION ALL
    SELECT u.id
    FROM public.skadia_accounts u
    JOIN segments s ON s.id = $2 AND ` + matchableSegmentSQL("s", "u.id") + `
    WHERE $5::uuid IS NULL
),
eligible_activity AS (
    SELECT a.id,
           a.user_id,
           a.started_at,
           atp.activity_trait_bucket_key
    FROM audience
    JOIN activities a ON a.user_id = audience.user_id
    JOIN activity_trait_projection atp
      ON atp.sport_type = a.sport_type
     AND atp.sub_type = COALESCE(NULLIF(a.sub_type, ''), '_')
     AND atp.is_indoor = COALESCE(a.is_indoor, false)
     AND atp.is_virtual = COALESCE(a.is_virtual, false)
     AND atp.is_electric = COALESCE(a.is_electric, false)
    WHERE ($3::timestamptz IS NULL OR a.started_at >= $3)
      AND ($4::timestamptz IS NULL OR a.started_at < $4)
),
candidate_activity AS MATERIALIZED (
    SELECT DISTINCT ea.id, ea.user_id
    FROM eligible_activity ea
    JOIN activity_tracks at ON at.activity_id = ea.id
    JOIN LATERAL (
        SELECT id, track
        FROM segment_versions
        WHERE segment_id = $2
          AND matching_contract_key = 'course_gps_v1'
          AND matching_contract_version = 1
          AND validity_basis <> 'rollback_retired'
          AND (valid_from_at IS NULL OR valid_from_at <= ea.started_at)
          AND (valid_until_at IS NULL OR ea.started_at < valid_until_at)
        ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
                 version_number DESC
        LIMIT 1
    ) sv ON true
    JOIN target_course_eligibility_projection cep
      ON cep.target_kind = 'segment'
     AND cep.target_id = $2
     AND cep.target_version_id = sv.id
     AND cep.activity_trait_bucket_key = ea.activity_trait_bucket_key
     AND cep.match_allowed = true
    WHERE at.track_full IS NOT NULL
      AND sv.track IS NOT NULL
      AND ` + segmentVersionsNearSQL("at.track_full", "$2") + `
      AND ` + Within100MetersSQL("at.track_full", "sv.track") + `

    UNION

    SELECT DISTINCT ea.id, ea.user_id
    FROM eligible_activity ea
    JOIN activity_tracks at ON at.activity_id = ea.id
    JOIN segments s ON s.id = $2 AND s.course_kind = 'checkpoint_sequence'
    JOIN LATERAL (
        SELECT id
        FROM segment_versions
        WHERE segment_id = $2
          AND matching_contract_key = 'checkpoint_sequence_v1'
          AND matching_contract_version = 1
          AND validity_basis <> 'rollback_retired'
          AND (valid_from_at IS NULL OR valid_from_at <= ea.started_at)
          AND (valid_until_at IS NULL OR ea.started_at < valid_until_at)
        ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
                 version_number DESC
        LIMIT 1
    ) sv ON true
    JOIN target_course_eligibility_projection cep
      ON cep.target_kind = 'segment'
     AND cep.target_id = $2
     AND cep.target_version_id = sv.id
     AND cep.activity_trait_bucket_key = ea.activity_trait_bucket_key
     AND cep.match_allowed = true
    WHERE at.track_full IS NOT NULL
      AND NOT EXISTS (
          SELECT 1
          FROM course_version_controls c
          WHERE c.segment_version_id = sv.id
            AND c.required = true
            AND NOT (
                (
                    c.geometry_shape IN ('point', 'circle')
                    AND ST_DWithin(
                        at.track_full::geography,
                        c.geom::geography,
                        GREATEST(COALESCE(c.hit_radius_m, c.area_radius_m, 0), 1)
                    )
                )
                OR (
                    c.geometry_shape IN ('polygon', 'multipolygon')
                    AND ST_Intersects(at.track_full, c.geom)
                )
            )
      )

    UNION

    SELECT se.activity_id, se.user_id
    FROM segment_efforts se
    JOIN activities a ON a.id = se.activity_id
    JOIN audience ON audience.user_id = se.user_id
    WHERE se.segment_id = $2
      AND se.superseded_at IS NULL
      AND (
          (($3::timestamptz IS NULL OR a.started_at >= $3)
           AND ($4::timestamptz IS NULL OR a.started_at < $4))
          OR ($6::uuid IS NOT NULL AND se.segment_version_id = $6::uuid)
      )
),
locked_activities AS MATERIALIZED (
    SELECT a.id
    FROM activities a
    WHERE a.id IN (
        SELECT id FROM candidate_activity
        UNION
        SELECT se.activity_id
        FROM segment_efforts se
        WHERE $6::uuid IS NOT NULL
          AND se.segment_id = $2
          AND se.segment_version_id = $6::uuid
          AND se.superseded_at IS NULL
    )
    ORDER BY a.id
    FOR KEY SHARE OF a
),
inserted AS (
    INSERT INTO segment_recalculation_run_activities (run_id, activity_id, user_id)
    SELECT $1, ca.id, ca.user_id
    FROM candidate_activity ca
    JOIN locked_activities la ON la.id = ca.id
    ORDER BY ca.id
    ON CONFLICT (run_id, activity_id) DO NOTHING
)
-- Consume every lock even if no activity is visible to the run.
SELECT count(*) FROM locked_activities`

// segmentRunOwnActivitiesKey marks in the metadata a run that can only contain
// activities of the user who asked for it.
const segmentRunOwnActivitiesKey = "own_activities_only"

// ownActivitiesOnlySQL tells whether the run is marked like that.
func ownActivitiesOnlySQL(run string) string {
	return `((` + run + `.metadata->>'` + segmentRunOwnActivitiesKey + `' = 'true') IS TRUE)`
}

// SegmentImportRunSource is the metadata source of runs queued by an import. An
// export can contain hundreds of segments, so these runs wait for all others.
const SegmentImportRunSource = "segment_import"

// segmentRunTurnSQL is the order in which workers take the runs. Those over own
// activities only go before those over the activities of everyone.
func segmentRunTurnSQL(run string) string {
	return `(` + run + `.metadata->>'source' = '` + SegmentImportRunSource + `') IS TRUE, NOT ` + ownActivitiesOnlySQL(run) + `, ` + run + `.created_at`
}

// freeSegmentRecalculationActivitySQL selects the activities of a run that a
// worker may claim.
const freeSegmentRecalculationActivitySQL = `(status = 'queued' OR (status = 'running' AND claimed_until < NOW()))`

// ClaimNextSegmentRecalculationActivity claims a free activity of the pending
// runs. It passes over locked ones: without a claim, there can still be work,
// see SegmentRecalculationActivityWaiting.
func (db *DB) ClaimNextSegmentRecalculationActivity(ctx context.Context, workerID string, ttl time.Duration) (*SegmentRecalculationActivityClaim, error) {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	claimTTL := fmt.Sprintf("%.0f seconds", ttl.Seconds())
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin segment recalculation claim: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Deleting a segment locks its runs before their activities. A claim takes
	// both without waiting, so that the two never block each other. The runs are
	// put in order before their activities are read. That way, only those up to
	// the first one with a free activity are locked.
	var claim SegmentRecalculationActivityClaim
	err = tx.QueryRow(ctx, `
		WITH picked AS (
			SELECT r.id AS run_id,
			       r.segment_id,
			       ra.activity_id,
			       ra.user_id,
			       ra.give_up
			FROM (
			    SELECT id, segment_id
			    FROM segment_recalculation_runs pending
			    WHERE status IN ('queued', 'running')
			    ORDER BY `+segmentRunTurnSQL("pending")+`
			    FOR KEY SHARE SKIP LOCKED
			) r
			CROSS JOIN LATERAL (
			    SELECT activity_id, user_id,
			           attempt_count >= $3 AS give_up
			    FROM segment_recalculation_run_activities
			    WHERE run_id = r.id
			      AND `+freeSegmentRecalculationActivitySQL+`
			    ORDER BY activity_id
			    FOR UPDATE SKIP LOCKED
			    LIMIT 1
			) ra
			LIMIT 1
		),
		updated AS (
			UPDATE segment_recalculation_run_activities ra
			SET status = 'running',
			    attempt_count = attempt_count + 1,
			    claim_token = gen_random_uuid(),
			    claimed_at = NOW(),
			    claimed_until = NOW() + $1::interval,
			    claimed_by = $2
			FROM picked
			WHERE ra.run_id = picked.run_id
			  AND ra.activity_id = picked.activity_id
			RETURNING ra.run_id, picked.segment_id, ra.activity_id, ra.user_id,
			          ra.claim_token, picked.give_up
		)
		SELECT run_id, segment_id, activity_id, user_id, claim_token::text, give_up
		FROM updated
	`, claimTTL, workerID, segmentRecalculationMaxAttempts).Scan(
		&claim.RunID, &claim.SegmentID, &claim.ActivityID, &claim.UserID, &claim.ClaimToken, &claim.GiveUp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, tx.Commit(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("claim segment recalculation activity: %w", err)
	}
	// This does not wait either: deleting the account of the actor locks the run
	// and then wants the claimed activity. The next claim marks the run instead,
	// and a run that is still queued can end as well.
	if _, err := tx.Exec(ctx, `
		UPDATE segment_recalculation_runs
		SET status = 'running',
		    started_at = COALESCE(started_at, NOW()),
		    claimed_at = NOW(),
		    claimed_by = $2
		WHERE id = (
			SELECT id
			FROM segment_recalculation_runs
			WHERE id = $1
			  AND status = 'queued'
			FOR NO KEY UPDATE SKIP LOCKED
		)
	`, claim.RunID, workerID); err != nil {
		return nil, fmt.Errorf("mark segment recalculation run running: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit segment recalculation claim: %w", err)
	}
	return &claim, nil
}

// SegmentRecalculationActivityWaiting reports whether a pending run has a free
// activity, also while another transaction has locked it.
func (db *DB) SegmentRecalculationActivityWaiting(ctx context.Context) (bool, error) {
	var waiting bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM segment_recalculation_runs r
			WHERE r.status IN ('queued', 'running')
			  AND EXISTS (
				SELECT 1
				FROM segment_recalculation_run_activities
				WHERE run_id = r.id
				  AND `+freeSegmentRecalculationActivitySQL+`
			  )
		)`).Scan(&waiting)
	return waiting, err
}

// lockSegmentRecalculationActivityTx locks a claimed activity and its run, and
// reports whether the run is still unfinished. The segment comes first, as in
// lockSegmentRecalculationSeedTx: storing an effort needs it, and deleting the
// segment goes on to its runs and their activities. The run is locked no
// stronger than its counters need, so that others can claim its activities.
func lockSegmentRecalculationActivityTx(ctx context.Context, tx pgx.Tx, claim SegmentRecalculationActivityClaim) (unfinished bool, err error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM segments WHERE id = $1 FOR KEY SHARE`, claim.SegmentID); err != nil {
		return false, fmt.Errorf("lock segment of a recalculated activity: %w", err)
	}
	err = tx.QueryRow(ctx, `
		SELECT r.status IN ('queued', 'running')
		FROM segment_recalculation_run_activities ra
		JOIN segment_recalculation_runs r ON r.id = ra.run_id
		WHERE ra.run_id = $1
		  AND ra.activity_id = $2
		  AND ra.claim_token = $3::uuid
		  AND ra.status = 'running'
		FOR NO KEY UPDATE OF r, ra
	`, claim.RunID, claim.ActivityID, claim.ClaimToken).Scan(&unfinished)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%w: stale segment recalculation activity claim", ErrSegmentValidation)
	}
	if err != nil {
		return false, fmt.Errorf("lock segment recalculation activity: %w", err)
	}
	return unfinished, nil
}

// segmentRecalculationOutcome is how a claimed activity of a run ended.
type segmentRecalculationOutcome struct {
	status       string // completed, skipped or failed
	errorCode    string
	errorMessage string
	efforts      SegmentEffortSupersedeResult
}

// Reasons why a recalculation run left out an activity.
const (
	// The run was given up by a server process of an earlier version.
	segmentRecalculationSkipRunEnded   = "run_ended"
	segmentRecalculationSkipNotVisible = "segment_not_visible"
)

// endSegmentRecalculationActivityTx ends a claimed activity. A skipped activity
// counts as processed, so that the progress of the run reaches the total. With
// the last activity, its worker takes the run over in order to finish it. A run
// that has ended already stays as it is. The caller holds
// lockSegmentRecalculationActivityTx, so no other activity of the run ends at
// the same time.
func endSegmentRecalculationActivityTx(ctx context.Context, tx pgx.Tx, claim SegmentRecalculationActivityClaim, outcome segmentRecalculationOutcome) error {
	if _, err := tx.Exec(ctx, `
		UPDATE segment_recalculation_run_activities
		SET status = $3,
		    error_code = NULLIF($4, ''),
		    error_message = NULLIF($5, ''),
		    processed_at = NOW(),
		    claimed_until = NULL
		WHERE run_id = $1
		  AND activity_id = $2
	`, claim.RunID, claim.ActivityID, outcome.status, outcome.errorCode, outcome.errorMessage); err != nil {
		return fmt.Errorf("end segment recalculation activity: %w", err)
	}
	failed := 0
	if outcome.status == "failed" {
		failed = 1
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_recalculation_runs r
		SET processed_activities = r.processed_activities + 1 - $2,
		    failed_activities = r.failed_activities + $2,
		    superseded_efforts = r.superseded_efforts + $3,
		    inserted_efforts = r.inserted_efforts + $4,
		    claimed_at = CASE WHEN pending.has_pending THEN r.claimed_at ELSE NOW() END,
		    claimed_by = CASE WHEN pending.has_pending THEN r.claimed_by ELSE ra.claimed_by END
		FROM segment_recalculation_run_activities ra,
		     (SELECT `+openSegmentRecalculationSQL("$1")+` AS has_pending) pending
		WHERE r.id = $1
		  AND r.status IN ('queued', 'running')
		  AND ra.run_id = r.id
		  AND ra.activity_id = $5
	`, claim.RunID, failed, outcome.efforts.Superseded, outcome.efforts.Inserted, claim.ActivityID); err != nil {
		return fmt.Errorf("count ended segment recalculation activity: %w", err)
	}
	return nil
}

// FailSegmentRecalculationActivity ends a claimed activity that could not be
// recalculated. The caller logs the cause: it may name internals. The lock of
// the activity comes first, as when efforts are stored, so that deleting the
// account waits for it before it goes on to the run.
func (db *DB) FailSegmentRecalculationActivity(ctx context.Context, claim SegmentRecalculationActivityClaim) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, claim.ActivityID); err != nil {
			return fmt.Errorf("lock activity that was not recalculated: %w", err)
		}
		if _, err := lockSegmentRecalculationActivityTx(ctx, tx, claim); err != nil {
			return err
		}
		return endSegmentRecalculationActivityTx(ctx, tx, claim, segmentRecalculationOutcome{
			status: "failed", errorCode: "activity_failed", errorMessage: "activity recalculation failed",
		})
	})
}

// ReleaseSegmentRecalculationActivity returns a claimed activity to its run, so
// that the next worker does not have to wait until the claim expires.
func (db *DB) ReleaseSegmentRecalculationActivity(ctx context.Context, claim SegmentRecalculationActivityClaim) error {
	if _, err := db.Pool.Exec(ctx, `
		UPDATE segment_recalculation_run_activities
		SET status = 'queued', claim_token = NULL, claimed_at = NULL, claimed_until = NULL, claimed_by = NULL,
		    attempt_count = attempt_count - 1
		WHERE run_id = $1 AND activity_id = $2 AND claim_token = $3::uuid AND status = 'running'`,
		claim.RunID, claim.ActivityID, claim.ClaimToken); err != nil {
		return fmt.Errorf("release segment recalculation activity: %w", err)
	}
	return nil
}

// segmentRunListedStep is the step in which a job list shows the duration of a
// run that may cover the activities of others.
const segmentRunListedStep = 10 * time.Second

// listedSegmentJobsSQL selects the segment recalculations of the @users that
// a job list may show. Of a run that may cover the activities of others, the
// list only tells that it is running or has ended, in steps of
// segmentRunListedStep. It has failed if an activity of the user or the refresh
// of the segment did.
var listedSegmentJobsSQL = `
	SELECT r.id,
	       r.actor_user_id AS user_id,
	       'segment_recalculation' AS job_type,
	       r.segment_id::text AS entity_id,
	       COALESCE(NULLIF(r.metadata->>'entity_name', ''), s.name) AS entity_name,
	       CASE WHEN r.status = 'queued' OR listed.ends_at > NOW() THEN 'running'
	            WHEN r.status = 'failed' AND NOT own.only AND r.failed_activities > 0 AND NOT EXISTS (
	                SELECT 1 FROM segment_recalculation_run_activities
	                WHERE run_id = r.id AND user_id = r.actor_user_id AND status = 'failed'
	            ) THEN 'completed'
	            ELSE r.status END AS status,
	       'recalculation' AS phase,
	       CASE WHEN own.only THEN LEAST(r.total_activities, r.processed_activities + r.failed_activities) ELSE 0 END::bigint AS progress_current,
	       CASE WHEN own.only THEN r.total_activities ELSE 0 END::bigint AS progress_total,
	       CASE WHEN own.only THEN COALESCE(r.started_at, r.created_at) ELSE r.created_at END AS started_at,
	       CASE WHEN listed.ends_at <= NOW() THEN listed.ends_at END AS finished_at,
	       NULL::text AS error
	FROM segment_recalculation_runs r
	JOIN segments s ON s.id = r.segment_id
	CROSS JOIN LATERAL (SELECT ` + ownActivitiesOnlySQL("r") + ` AS only) own
	CROSS JOIN LATERAL (
	    SELECT CASE WHEN own.only OR r.completed_at IS NULL THEN r.completed_at
	                ELSE r.created_at + make_interval(secs => step.seconds
	                    * GREATEST(1, CEIL(EXTRACT(EPOCH FROM r.completed_at - r.created_at) / step.seconds)))
	           END AS ends_at
	    FROM (SELECT ` + strconv.Itoa(int(segmentRunListedStep.Seconds())) + ` AS seconds) step
	) listed
	WHERE r.actor_user_id = ANY(@users::uuid[])
	  AND r.metadata->>'visibility' = 'user_visible'
	  AND (
	        r.status IN ('queued', 'running')
	        OR (r.status IN ('completed', 'failed')
	            AND listed.ends_at > NOW() - INTERVAL '5 minutes')
	      )`

func (db *DB) ListActiveSegmentRecalculationJobs(ctx context.Context, userID string) ([]BackgroundJob, error) {
	rows, err := db.Pool.Query(ctx, listedSegmentJobsSQL+`
		ORDER BY started_at DESC`, pgx.StrictNamedArgs{"users": []string{userID}})
	if err != nil {
		return nil, fmt.Errorf("list active segment recalculation jobs: %w", err)
	}
	defer rows.Close()

	jobs := []BackgroundJob{}
	for rows.Next() {
		var job BackgroundJob
		var entityID, entityName string
		if err := rows.Scan(
			&job.ID,
			&job.UserID,
			&job.JobType,
			&entityID,
			&entityName,
			&job.Status,
			&job.Phase,
			&job.ProgressCurrent,
			&job.ProgressTotal,
			&job.StartedAt,
			&job.FinishedAt,
			&job.Error,
		); err != nil {
			return nil, fmt.Errorf("scan active segment recalculation job: %w", err)
		}
		job.EntityID = &entityID
		job.EntityName = &entityName
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active segment recalculation jobs: %w", err)
	}
	return jobs, nil
}

// SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx replaces the
// current efforts of an activity on the segments without deleting history. All
// of them go, whatever part of the activity they lie in: the version of a
// segment is chosen by the start of the activity. The old rows are marked
// first, so that the index on the current match identities accepts the new ones.
// The caller holds LockSegmentEffortReplacementTx.
func SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx context.Context, tx pgx.Tx, activityID, userID string, segmentIDs []string, efforts []*model.SegmentEffort, checkpointMatches []model.CheckpointMatchedEffort, runID *string) (SegmentEffortSupersedeResult, error) {
	if len(segmentIDs) == 0 {
		return SegmentEffortSupersedeResult{}, nil
	}

	segmentSet := make(map[string]struct{}, len(segmentIDs))
	for _, segmentID := range segmentIDs {
		segmentSet[segmentID] = struct{}{}
	}
	filteredEfforts := make([]*model.SegmentEffort, 0, len(efforts))
	for _, effort := range efforts {
		if effort == nil {
			continue
		}
		if _, ok := segmentSet[effort.SegmentID]; !ok {
			continue
		}
		effort.CreatedByRecalculationRunID = runID
		effort.SupersededAt = nil
		effort.SupersededReason = nil
		effort.SupersededByRecalculationRunID = nil
		effort.SupersededByEffortID = nil
		filteredEfforts = append(filteredEfforts, effort)
	}
	filteredCheckpoint := make([]model.CheckpointMatchedEffort, 0, len(checkpointMatches))
	for _, match := range checkpointMatches {
		if match.Effort == nil {
			continue
		}
		if _, ok := segmentSet[match.Effort.SegmentID]; !ok {
			continue
		}
		match.Effort.CreatedByRecalculationRunID = runID
		match.Effort.SupersededAt = nil
		match.Effort.SupersededReason = nil
		match.Effort.SupersededByRecalculationRunID = nil
		match.Effort.SupersededByEffortID = nil
		filteredCheckpoint = append(filteredCheckpoint, match)
	}

	superseded, err := markActiveSegmentEffortsSupersededTx(ctx, tx, activityID, userID, segmentIDs, runID)
	if err != nil {
		return SegmentEffortSupersedeResult{}, err
	}
	inserted, err := insertSegmentEffortsStrictTx(ctx, tx, filteredEfforts)
	if err != nil {
		return SegmentEffortSupersedeResult{}, err
	}
	if err := linkSupersededReplacementEffortsTx(ctx, tx, superseded, inserted, runID); err != nil {
		return SegmentEffortSupersedeResult{}, err
	}
	if err := InsertCheckpointMatchedEffortsTx(ctx, tx, filteredCheckpoint); err != nil {
		return SegmentEffortSupersedeResult{}, err
	}
	return SegmentEffortSupersedeResult{Superseded: len(superseded), Inserted: len(inserted) + len(filteredCheckpoint)}, nil
}

func markActiveSegmentEffortsSupersededTx(ctx context.Context, tx pgx.Tx, activityID, userID string, segmentIDs []string, runID *string) ([]supersededEffortRef, error) {
	reason := "admin_correction"
	if runID != nil {
		reason = "recalculated_removed"
	}
	if err := lockCurrentEffortsTx(ctx, tx, `
		se.activity_id = $1 AND se.user_id = $2 AND se.segment_id = ANY($3::uuid[])`, activityID, userID, segmentIDs); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		UPDATE segment_efforts
		SET superseded_at = NOW(),
		    superseded_reason = $4,
		    superseded_by_recalculation_run_id = $5,
		    superseded_by_effort_id = NULL
		WHERE activity_id = $1
		  AND user_id = $2
		  AND segment_id = ANY($3::uuid[])
		  AND superseded_at IS NULL
		RETURNING id, COALESCE(match_identity_key, ''), started_at`,
		activityID, userID, segmentIDs, reason, runID)
	if err != nil {
		return nil, fmt.Errorf("supersede active segment efforts: %w", err)
	}
	defer rows.Close()

	var refs []supersededEffortRef
	for rows.Next() {
		var ref supersededEffortRef
		if err := rows.Scan(&ref.id, &ref.matchIdentityKey, &ref.startedAt); err != nil {
			return nil, fmt.Errorf("scan superseded segment effort: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("supersede active segment efforts: %w", err)
	}
	return refs, nil
}

type insertedEffortRef struct {
	id               string
	matchIdentityKey string
	startedAt        time.Time
}

func insertSegmentEffortsStrictTx(ctx context.Context, tx pgx.Tx, efforts []*model.SegmentEffort) ([]insertedEffortRef, error) {
	inserted := make([]insertedEffortRef, 0, len(efforts))
	for _, effort := range efforts {
		var ref insertedEffortRef
		err := tx.QueryRow(ctx, `
			INSERT INTO segment_efforts (
				segment_id, segment_version_id, activity_id, user_id,
				started_at, elapsed_time_s, is_reverse,
				sport_type, sub_type, gear_id,
				avg_speed_ms, avg_heart_rate, avg_power_w,
				distance_m, elevation_gain_m,
				matching_contract_key, matching_contract_version,
				match_source_type, match_source_id, match_identity_key,
				occurrence_index, occurrence_hash, superseded_by_effort_id,
				superseded_at, superseded_reason, superseded_by_recalculation_run_id,
				created_by_recalculation_run_id, leaderboard_equivalence_group_id,
				leaderboard_sport_type, leaderboard_sub_type,
				leaderboard_equipment_class, leaderboard_assist_class,
				leaderboard_indoor_policy_state, leaderboard_virtual_policy_state,
				leaderboard_electric_policy_state, leaderboard_direction,
				leaderboard_version_policy_key,
				leaderboard_contract_key, leaderboard_contract_version,
				activity_trait_bucket_key, eligibility_policy_key,
				eligibility_policy_version, eligibility_source_hash,
				in_leaderboard
			) VALUES (
				$1, $2, $3, $4,
				$5, $6, $7,
				$8, $9, $10,
				$11, $12, $13,
				$14, $15,
				$16, $17,
				$18, $19, $20,
				$21, $22, $23,
				$24, $25, $26,
				$27, $28,
				$29, $30,
				$31, $32,
				$33, $34,
				$35, $36,
				$37,
				$38, $39,
				$40, $41,
				$42, $43,
				$44
			)
			RETURNING id, COALESCE(match_identity_key, ''), started_at`,
			effort.SegmentID, effort.SegmentVersionID, effort.ActivityID, effort.UserID,
			effort.StartedAt, effort.ElapsedTimeS, effort.IsReverse, effort.SportType, effort.SubType,
			effort.GearID, effort.AvgSpeedMs, effort.AvgHeartRate, effort.AvgPowerW,
			effort.DistanceM, effort.ElevationGainM,
			nullableString(effort.MatchingContractKey), nullableInt(effort.MatchingContractVersion),
			nullableString(effort.MatchSourceType), nullableString(effort.MatchSourceID), nullableString(effort.MatchIdentityKey),
			effort.OccurrenceIndex, effort.OccurrenceHash, effort.SupersededByEffortID,
			effort.SupersededAt, effort.SupersededReason, effort.SupersededByRecalculationRunID,
			effort.CreatedByRecalculationRunID, nullableString(effort.LeaderboardEquivalenceGroupID),
			nullableString(effort.LeaderboardSportType), nullableString(effort.LeaderboardSubType),
			nullableString(effort.LeaderboardEquipmentClass), nullableString(effort.LeaderboardAssistClass),
			nullableString(effort.LeaderboardIndoorPolicyState), nullableString(effort.LeaderboardVirtualPolicyState),
			nullableString(effort.LeaderboardElectricPolicyState), nullableString(effort.LeaderboardDirection),
			nullableString(effort.LeaderboardVersionPolicyKey),
			nullableString(effort.LeaderboardContractKey), nullableInt(effort.LeaderboardContractVersion),
			nullableString(effort.ActivityTraitBucketKey), segmentEffortEligibilityPolicyKey(effort),
			segmentEffortEligibilityPolicyVersion(effort), nullableString(effort.EligibilitySourceHash),
			segmentEffortInLeaderboard(effort),
		).Scan(&ref.id, &ref.matchIdentityKey, &ref.startedAt)
		if err != nil {
			return nil, fmt.Errorf("strict insert segment effort: %w", err)
		}
		inserted = append(inserted, ref)
	}
	return inserted, nil
}

func linkSupersededReplacementEffortsTx(ctx context.Context, tx pgx.Tx, superseded []supersededEffortRef, inserted []insertedEffortRef, runID *string) error {
	if len(superseded) == 0 || len(inserted) == 0 {
		return nil
	}
	replacements := make(map[string]string, len(inserted))
	for _, ref := range inserted {
		if ref.matchIdentityKey == "" {
			continue
		}
		replacements[segmentReplacementKey(ref.matchIdentityKey, ref.startedAt)] = ref.id
	}
	reason := "admin_correction"
	if runID != nil {
		reason = "recalculated_replaced"
	}
	for _, ref := range superseded {
		if ref.matchIdentityKey == "" {
			continue
		}
		replacementID, ok := replacements[segmentReplacementKey(ref.matchIdentityKey, ref.startedAt)]
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE segment_efforts
			SET superseded_by_effort_id = $2,
			    superseded_reason = $3
			WHERE id = $1`, ref.id, replacementID, reason); err != nil {
			return fmt.Errorf("link superseded segment effort replacement: %w", err)
		}
	}
	return nil
}

func segmentReplacementKey(matchIdentityKey string, startedAt time.Time) string {
	return matchIdentityKey + "\x00" + startedAt.UTC().Format(time.RFC3339Nano)
}
