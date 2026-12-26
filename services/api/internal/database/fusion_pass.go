package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Phases of fusion_queue_compute: whether the pass compares all pairs or only
// those that are new or changed since the last pass.
const (
	JobPhaseFusionFullCheck   = "fusion_full_check"
	JobPhaseFusionChangeCheck = "fusion_change_check"
)

// FusionPair is a pair of recordings the candidate search lists, in canonical
// order (ActivityIDA < ActivityIDB).
type FusionPair struct {
	ActivityIDA string
	ActivityIDB string
	// Fingerprint identifies everything the comparison of the pair depends on.
	Fingerprint string
	// Known is set when an earlier pass compared the pair with the same
	// fingerprint and its result is still stored. IsCandidate is that result.
	Known       bool
	IsCandidate bool
}

type fusionPairKey struct{ a, b string }

func (p FusionPair) key() fusionPairKey { return fusionPairKey{p.ActivityIDA, p.ActivityIDB} }

// FusionPass is the state one pass works on, read in a single snapshot. A
// change that commits later has a different sequence or fingerprint, so the
// next pass sees it.
type FusionPass struct {
	InvalidationSeq int64
	Threshold       float64
	TimeWindowMin   int
	// Pairs lists all pairs, ordered by ActivityIDA.
	Pairs []FusionPair
}

// Pending returns the pairs that have to be compared.
func (p FusionPass) Pending() []FusionPair {
	var pending []FusionPair
	for _, pair := range p.Pairs {
		if !pair.Known {
			pending = append(pending, pair)
		}
	}
	return pending
}

// JobPhase returns the job phase of the pass. It compares everything when no
// result is known, as in the first pass of an account, after
// RequestFusionRescan or with a new version of the comparison.
func (p FusionPass) JobPhase() string {
	if len(p.Pairs) > 0 && len(p.Pending()) == len(p.Pairs) {
		return JobPhaseFusionFullCheck
	}
	return JobPhaseFusionChangeCheck
}

// FusionPairResult is the outcome of one comparison. Candidate is nil when the
// recordings do not match.
type FusionPairResult struct {
	Pair      FusionPair
	Candidate *FusionCandidateInsert
}

// FusionPassOutcome tells what ApplyFusionPass did.
type FusionPassOutcome struct {
	// Applied is false when a pass of this or a newer state had already been
	// applied. Nothing was changed then.
	Applied bool
	// Complete is set when the cache now holds the state of the pass.
	Complete bool
	// Unsettled excludes pairs from grouping when their comparison is
	// pending or an obsolete candidate may still be locked.
	Unsettled []FusionPair
}

// LoadFusionPass lists the pairs of a user's recordings that ran at the same
// time and marks those whose result is known. The list always covers the whole
// account, so an added, moved or removed activity takes effect on all its
// neighbours; only the route comparison of the pending pairs is expensive.
// compareVersion is the version of that comparison
// (importer.Tier2CompareVersion). ErrNotFound means that the user does not
// exist.
//
// Pairs, inputs and stored results are read on their own and joined here: a
// single statement has to guess how many pairs there are, and with outdated
// statistics of the account it chose plans of quadratic cost.
func (db *DB) LoadFusionPass(ctx context.Context, userID string, compareVersion int) (FusionPass, error) {
	var pass FusionPass
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, db.Pool, opts, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT fusion_invalidation_seq FROM users WHERE id = $1`, userID).Scan(&pass.InvalidationSeq)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load fusion sequence: %w", err)
		}
		settings, err := importSettingsOn(ctx, tx, userID, false)
		if err != nil {
			return err
		}
		pass.Threshold = float64(settings.GPSDuplicateThreshold)
		pass.TimeWindowMin = settings.FusionTimeWindowMin

		keys, err := listFusionPairs(ctx, tx, userID, pass.TimeWindowMin)
		if err != nil {
			return err
		}
		sides, err := loadFusionSideInputs(ctx, tx, userID, keys)
		if err != nil {
			return err
		}
		stored, err := loadStoredFusionPairs(ctx, tx, userID)
		if err != nil {
			return err
		}
		common := fmt.Sprintf("%d|%d", settings.GPSDuplicateThreshold, compareVersion)
		pass.Pairs = make([]FusionPair, len(keys))
		for i, key := range keys {
			sum := sha256.Sum256([]byte(sides[key.a] + "|" + sides[key.b] + "|" + common))
			pair := FusionPair{ActivityIDA: key.a, ActivityIDB: key.b, Fingerprint: hex.EncodeToString(sum[:])}
			pair.Known, pair.IsCandidate = stored.result(pair)
			pass.Pairs[i] = pair
		}
		return nil
	})
	if err != nil {
		return FusionPass{}, err
	}
	return pass, nil
}

// fusionPairsSQL lists the pairs of a user's recordings, ordered by id.
// $1 is the user; for $2 and $3 see fusionPartnersSQL.
var fusionPairsSQL = `
	WITH refs AS MATERIALIZED (` + fusionReferenceSQL + ` WHERE a.user_id = $1 AND ` + fusionRefSQL + `),
	pairs AS MATERIALIZED (
		SELECT DISTINCT LEAST(ref.id, partner.id) AS id_a, GREATEST(ref.id, partner.id) AS id_b
		FROM refs ref
		CROSS JOIN LATERAL (` + fusionPartnersSQL + `) partner
	)
	SELECT p.id_a::text, p.id_b::text FROM pairs p ORDER BY p.id_a, p.id_b`

func listFusionPairs(ctx context.Context, q Querier, userID string, timeWindowMin int) ([]fusionPairKey, error) {
	maxDurationSec, err := maxFusionDurationSec(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, fusionPairsSQL, userID, int64(timeWindowMin)*60, maxDurationSec)
	if err != nil {
		return nil, fmt.Errorf("list fusion pairs: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (key fusionPairKey, err error) {
		err = row.Scan(&key.a, &key.b)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("list fusion pairs: %w", err)
	}
	return keys, nil
}

// fusionSideInputsSQL reads for every activity of a user the revision of its
// stream and what the comparison takes from its row: the start time and the
// fields importer.countFields counts, under the same condition.
// TestFusionFingerprintFollowsCountFields keeps both in step.
const fusionSideInputsSQL = `
	SELECT a.id::text, a.streams_rev, ROW(
		EXTRACT(EPOCH FROM a.started_at),
		COALESCE(a.avg_heart_rate > 0, false), COALESCE(a.max_heart_rate > 0, false),
		COALESCE(a.avg_power_w > 0, false), COALESCE(a.max_power_w > 0, false),
		COALESCE(a.avg_cadence > 0, false), COALESCE(a.avg_temperature_c <> 0, false),
		COALESCE(a.elevation_gain_m > 0, false), COALESCE(a.distance_m > 0, false)
	)::text
	FROM activities a
	WHERE a.user_id = $1`

// fusionSideTracksSQL lists the streams of each route in the order
// FusionTrackIDsOn returns them. The user is a column of a materialized CTE
// and not a constant: for an account the statistics do not know yet the
// planner expects one row and would read the whole account for each route.
const fusionSideTracksSQL = `
	WITH wanted AS MATERIALIZED (SELECT unnest($2::uuid[]) AS id, $1::uuid AS user_id)
	SELECT wanted.id::text, track.source_id::text
	FROM wanted
	CROSS JOIN LATERAL (
		SELECT r.source_id
		FROM public.skadia_activity_recording_sources r
		WHERE r.user_id = wanted.user_id AND r.root_id = wanted.id
		ORDER BY r.source_started_at, r.source_id
	) track`

// loadFusionSideInputs returns for each activity of the pairs a text that
// changes whenever the comparison would read something else.
func loadFusionSideInputs(ctx context.Context, q Querier, userID string, pairs []fusionPairKey) (map[string]string, error) {
	inputs, streamRevs := make(map[string]string), make(map[string]int64)
	var id, text string
	var rev int64
	rows, err := q.Query(ctx, fusionSideInputsSQL, userID)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&id, &rev, &text}, func() error {
			inputs[id], streamRevs[id] = text, rev
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("load compared values: %w", err)
	}

	ids := make(map[string]bool)
	for _, pair := range pairs {
		ids[pair.a], ids[pair.b] = true, true
	}
	var trackID string
	rows, err = q.Query(ctx, fusionSideTracksSQL, userID, slices.Collect(maps.Keys(ids)))
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&id, &trackID}, func() error {
			inputs[id] += "," + trackID + ":" + strconv.FormatInt(streamRevs[trackID], 10)
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("load compared tracks: %w", err)
	}
	return inputs, nil
}

// storedFusionPairs is what the tables hold for an account.
type storedFusionPairs struct {
	checks     map[fusionPairKey]storedFusionCheck
	candidates map[fusionPairKey]bool // whether the user dismissed the row
}

type storedFusionCheck struct {
	fingerprint string
	isCandidate bool
}

// result returns the stored result of a pair. It counts only for the same
// fingerprint, and a match only while its candidate row exists: a row that has
// disappeared, as after a merge, has to be found again.
func (s storedFusionPairs) result(pair FusionPair) (known, isCandidate bool) {
	check, ok := s.checks[pair.key()]
	if !ok || check.fingerprint != pair.Fingerprint {
		return false, false
	}
	if check.isCandidate {
		_, ok = s.candidates[pair.key()]
	}
	return ok, ok && check.isCandidate
}

func loadStoredFusionPairs(ctx context.Context, q Querier, userID string) (storedFusionPairs, error) {
	stored := storedFusionPairs{
		checks:     make(map[fusionPairKey]storedFusionCheck),
		candidates: make(map[fusionPairKey]bool),
	}
	var key fusionPairKey
	var check storedFusionCheck
	rows, err := q.Query(ctx,
		`SELECT activity_id_a::text, activity_id_b::text, fingerprint, is_candidate
		 FROM fusion_pair_checks WHERE user_id = $1`, userID)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key.a, &key.b, &check.fingerprint, &check.isCandidate}, func() error {
			stored.checks[key] = check
			return nil
		})
	}
	if err != nil {
		return stored, fmt.Errorf("load compared fusion pairs: %w", err)
	}
	var dismissed bool
	rows, err = q.Query(ctx,
		`SELECT activity_id_a::text, activity_id_b::text, dismissed_at IS NOT NULL
		 FROM fusion_candidates WHERE user_id = $1`, userID)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key.a, &key.b, &dismissed}, func() error {
			stored.candidates[key] = dismissed
			return nil
		})
	}
	if err != nil {
		return stored, fmt.Errorf("load fusion candidates: %w", err)
	}
	return stored, nil
}

// Concurrency protocol of the writers of fusion_candidates and
// fusion_pair_checks. A pass stores its results in many short transactions
// (StoreFusionResults) and ends with one that prunes and advances the sequence
// (ApplyFusionPass). Lock order:
//
//	advisory lock of the account -> users -> activities -> fusion_candidates
//	-> fusion_pair_checks
//
// A concurrent DELETE FROM activities goes the other way: activities, then
// both tables via ON DELETE CASCADE, then users via trigger. So after the
// users row nothing here waits for a row:
//  1. The advisory lock serializes the passes of an account.
//     fusion_computed_seq changes only under it. A pass whose sequence has
//     already been computed writes nothing.
//  2. Storing takes the users row FOR KEY SHARE. That does not block the
//     trigger or a change of the settings, but waits for the deletion of the
//     account before anything else is locked. Only the final transaction takes
//     it FOR NO KEY UPDATE.
//  3. Activities are locked FOR KEY SHARE SKIP LOCKED. A deletion or a merge
//     (FOR UPDATE) that holds one is not waited for, and the other way round
//     they only meet the activities of one small batch.
//  4. Existing candidate rows are locked with SKIP LOCKED before they are
//     changed, and rows of both tables before they are pruned, so a dismissal
//     or a cascade is not waited for either. The stored rows belong to
//     activities held under 3, so no cascade holds one of them. A rescan may
//     hold rows of fusion_pair_checks; it waits for nothing itself.
//
// A pair that was skipped has no current result. ApplyFusionPass then does not
// advance the sequence, and a later pass compares the pair, even if the other
// transaction rolls back. The same check finds results that a slower parallel
// pass has replaced: its rows carry the fingerprint of the state it has read.
func lockFusionPassesTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('fusion_candidates:' || $1, 0))`,
		userID,
	); err != nil {
		return fmt.Errorf("acquire fusion_candidates advisory lock: %w", err)
	}
	return nil
}

// StoreFusionResults stores finished comparisons of a pass: for each pair the
// compared state together with the candidate row of a match, or neither. It
// removes nothing and leaves the cache stale, so a pass can call it while it is
// still comparing, and the next one continues where it ended. Dismissed
// candidates stay dismissed. ErrNotFound means that the user does not exist.
func (db *DB) StoreFusionResults(ctx context.Context, userID string, pass FusionPass, results []FusionPairResult) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockFusionPassesTx(ctx, tx, userID); err != nil {
			return err
		}
		var computedSeq int64
		err := tx.QueryRow(ctx, `SELECT fusion_computed_seq FROM users WHERE id = $1 FOR KEY SHARE`, userID).Scan(&computedSeq)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load user fusion_computed_seq: %w", err)
		}
		if pass.InvalidationSeq <= computedSeq {
			return nil
		}
		alive, err := lockFusionActivitiesTx(ctx, tx, userID, results)
		if err != nil {
			return err
		}
		busy, err := lockFusionCandidatesTx(ctx, tx, userID, results)
		if err != nil {
			return err
		}
		storable := slices.DeleteFunc(slices.Clone(results), func(r FusionPairResult) bool {
			return !alive[r.Pair.ActivityIDA] || !alive[r.Pair.ActivityIDB] || busy[r.Pair.key()]
		})
		if err := upsertFusionCandidatesTx(ctx, tx, userID, storable); err != nil {
			return err
		}
		return upsertFusionPairChecksTx(ctx, tx, userID, storable)
	})
}

// ApplyFusionPass ends a pass whose results are stored: it removes the
// candidates the pass no longer supports and marks its state as computed.
// failed are the pairs that could not be compared; they do not keep the pass
// from being complete.
//
// The candidate of a pair without a current result stays as it is. Every other
// candidate that is not a stored match is removed unless the user dismissed it.
// ErrNotFound means that the user does not exist.
func (db *DB) ApplyFusionPass(ctx context.Context, userID string, pass FusionPass, failed []FusionPair) (FusionPassOutcome, error) {
	var outcome FusionPassOutcome
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockFusionPassesTx(ctx, tx, userID); err != nil {
			return err
		}
		var err error
		outcome, err = applyFusionPassTx(ctx, tx, userID, pass, failed)
		return err
	})
	if err != nil {
		return FusionPassOutcome{}, err
	}
	return outcome, nil
}

// applyFusionPassTx requires lockFusionPassesTx.
func applyFusionPassTx(ctx context.Context, tx pgx.Tx, userID string, pass FusionPass, failed []FusionPair) (FusionPassOutcome, error) {
	var outcome FusionPassOutcome
	// Read before the users row is locked, which every import needs. Only
	// passes add rows, and what else removes results advances the sequence.
	stored, err := loadStoredFusionPairs(ctx, tx, userID)
	if err != nil {
		return outcome, err
	}
	var computedSeq int64
	err = tx.QueryRow(ctx, `SELECT fusion_computed_seq FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&computedSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return outcome, ErrNotFound
	}
	if err != nil {
		return outcome, fmt.Errorf("load user fusion_computed_seq: %w", err)
	}
	if pass.InvalidationSeq <= computedSeq {
		return outcome, nil
	}
	outcome.Applied = true

	listed := make(map[fusionPairKey]bool, len(pass.Pairs)) // whether a candidate row stays
	for _, pair := range pass.Pairs {
		known, isCandidate := stored.result(pair)
		listed[pair.key()] = !known || isCandidate
		if !known {
			outcome.Unsettled = append(outcome.Unsettled, pair)
		}
	}
	var staleCandidates, staleChecks []fusionPairKey
	for key, dismissed := range stored.candidates {
		if !dismissed && !listed[key] {
			staleCandidates = append(staleCandidates, key)
		}
	}
	for key := range stored.checks {
		if _, ok := listed[key]; !ok {
			staleChecks = append(staleChecks, key)
		}
	}

	pruned, err := pruneFusionPairsTx(ctx, tx, "fusion_candidates", " AND dismissed_at IS NULL", userID, staleCandidates)
	if err != nil {
		return outcome, err
	}
	// A skipped row is harmless here: it applies only while its fingerprint does.
	if _, err := pruneFusionPairsTx(ctx, tx, "fusion_pair_checks", "", userID, staleChecks); err != nil {
		return outcome, err
	}
	outcome.Complete = pruned
	if pruned {
		open, err := hasOpenFusionPair(ctx, tx, userID, outcome.Unsettled, failed)
		if err != nil {
			return outcome, err
		}
		outcome.Complete = !open
	} else {
		// A lock kept at least one obsolete candidate in the table. Exclude
		// these keys from grouping without holding up unrelated matches.
		for _, key := range staleCandidates {
			outcome.Unsettled = append(outcome.Unsettled, FusionPair{ActivityIDA: key.a, ActivityIDB: key.b})
		}
	}
	if outcome.Complete {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET fusion_computed_seq = $2 WHERE id = $1`,
			userID, pass.InvalidationSeq,
		); err != nil {
			return outcome, fmt.Errorf("update fusion_computed_seq: %w", err)
		}
	}
	return outcome, nil
}

// pruneFusionPairsTx deletes the rows of the pairs that satisfy where and are
// not locked. It reports whether none of them is left.
func pruneFusionPairsTx(ctx context.Context, tx pgx.Tx, table, where, userID string, pairs []fusionPairKey) (bool, error) {
	if len(pairs) == 0 {
		return true, nil
	}
	rowsSQL := ` FROM ` + table + ` WHERE user_id = $1 AND ` + fusionRowInPairsSQL + where
	tag, err := tx.Exec(ctx,
		`DELETE FROM `+table+` WHERE ctid = ANY (ARRAY(SELECT ctid`+rowsSQL+` FOR UPDATE SKIP LOCKED))`,
		userID, joinFusionPairs(pairs))
	if err != nil {
		return false, fmt.Errorf("prune %s: %w", table, err)
	}
	if tag.RowsAffected() == int64(len(pairs)) {
		return true, nil
	}
	var left bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+rowsSQL+`)`, userID, joinFusionPairs(pairs)).Scan(&left); err != nil {
		return false, fmt.Errorf("check skipped rows of %s: %w", table, err)
	}
	return !left, nil
}

// fusionRowInPairsSQL is the condition for a row to belong to one of the pairs
// $2 (joinFusionPairs). The server looks each row up in a hash table, so a
// statement costs one scan of the account's rows. A join with the pairs needs
// good statistics: without them it scans all rows for every pair.
const fusionRowInPairsSQL = `activity_id_a::text || activity_id_b::text = ANY ($2::text[])`

func joinFusionPairs(pairs []fusionPairKey) []string {
	joined := make([]string, len(pairs))
	for i, pair := range pairs {
		joined[i] = pair.a + pair.b
	}
	return joined
}

// hasOpenFusionPair reports whether a later pass can still settle one of the
// pairs: it did not fail and both activities exist.
func hasOpenFusionPair(ctx context.Context, q Querier, userID string, unsettled, failed []FusionPair) (bool, error) {
	given := make(map[fusionPairKey]bool, len(failed))
	for _, pair := range failed {
		given[pair.key()] = true
	}
	var open []FusionPair
	var ids []string
	for _, pair := range unsettled {
		if !given[pair.key()] {
			open = append(open, pair)
			ids = append(ids, pair.ActivityIDA, pair.ActivityIDB)
		}
	}
	if len(open) == 0 {
		return false, nil
	}
	rows, err := q.Query(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return false, fmt.Errorf("check unsettled fusion pairs: %w", err)
	}
	existing, err := collectFusionIDs(rows)
	if err != nil {
		return false, fmt.Errorf("check unsettled fusion pairs: %w", err)
	}
	return slices.ContainsFunc(open, func(pair FusionPair) bool {
		return existing[pair.ActivityIDA] && existing[pair.ActivityIDB]
	}), nil
}

func collectFusionIDs(rows pgx.Rows) (map[string]bool, error) {
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set, err
}

// lockFusionActivitiesTx locks the activities of the compared pairs against
// deletion and returns those it got.
func lockFusionActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, results []FusionPairResult) (map[string]bool, error) {
	ids := make([]string, 0, len(results)*2)
	for _, r := range results {
		ids = append(ids, r.Pair.ActivityIDA, r.Pair.ActivityIDB)
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text FROM activities
		 WHERE user_id = $1 AND id = ANY($2::uuid[])
		 ORDER BY id ASC
		 FOR KEY SHARE SKIP LOCKED`,
		userID, ids,
	)
	if err != nil {
		return nil, fmt.Errorf("lock compared activities: %w", err)
	}
	alive, err := collectFusionIDs(rows)
	if err != nil {
		return nil, fmt.Errorf("lock compared activities: %w", err)
	}
	return alive, nil
}

// lockFusionCandidatesTx locks the existing candidate rows the matches will
// update and returns the pairs whose row it did not get, because another
// transaction holds or has just deleted it. Only passes add rows, so none
// appears after the first query.
func lockFusionCandidatesTx(ctx context.Context, tx pgx.Tx, userID string, results []FusionPairResult) (map[fusionPairKey]bool, error) {
	busy := make(map[fusionPairKey]bool)
	var matches []fusionPairKey
	for _, r := range results {
		if r.Candidate != nil {
			matches = append(matches, r.Pair.key())
		}
	}
	if len(matches) == 0 {
		return busy, nil
	}
	const rowsSQL = `SELECT activity_id_a::text, activity_id_b::text FROM fusion_candidates
		 WHERE user_id = $1 AND ` + fusionRowInPairsSQL
	for _, step := range []struct {
		sql  string
		busy bool
	}{{rowsSQL, true}, {rowsSQL + ` FOR UPDATE SKIP LOCKED`, false}} {
		var key fusionPairKey
		rows, err := tx.Query(ctx, step.sql, userID, joinFusionPairs(matches))
		if err == nil {
			_, err = pgx.ForEachRow(rows, []any{&key.a, &key.b}, func() error {
				busy[key] = step.busy
				return nil
			})
		}
		if err != nil {
			return nil, fmt.Errorf("lock fusion candidates: %w", err)
		}
	}
	return busy, nil
}

// upsertFusionCandidatesTx stores the matches among the results. A new row
// waits for AnnounceNewFusionCandidates.
func upsertFusionCandidatesTx(ctx context.Context, tx pgx.Tx, userID string, results []FusionPairResult) error {
	batch := &pgx.Batch{}
	for _, r := range results {
		c := r.Candidate
		if c == nil {
			continue
		}
		batch.Queue(`
			INSERT INTO fusion_candidates
				(user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec, computed_at, announced)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NOW(), false)
			ON CONFLICT (user_id, activity_id_a, activity_id_b) DO UPDATE
			SET overlap_percent  = EXCLUDED.overlap_percent,
			    field_richness_a = EXCLUDED.field_richness_a,
			    field_richness_b = EXCLUDED.field_richness_b,
			    time_diff_sec    = EXCLUDED.time_diff_sec,
			    computed_at      = NOW()`,
			userID, c.ActivityIDA, c.ActivityIDB, c.OverlapPercent, c.FieldRichnessA, c.FieldRichnessB, c.TimeDiffSec,
		)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("upsert fusion candidates: %w", err)
	}
	return nil
}

func upsertFusionPairChecksTx(ctx context.Context, tx pgx.Tx, userID string, results []FusionPairResult) error {
	var a, b, fingerprints []string
	var isCandidate []bool
	for _, r := range results {
		a, b = append(a, r.Pair.ActivityIDA), append(b, r.Pair.ActivityIDB)
		fingerprints = append(fingerprints, r.Pair.Fingerprint)
		isCandidate = append(isCandidate, r.Candidate != nil)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fusion_pair_checks (user_id, activity_id_a, activity_id_b, fingerprint, is_candidate)
		SELECT $1, c.a, c.b, c.fingerprint, c.is_candidate
		FROM unnest($2::uuid[], $3::uuid[], $4::text[], $5::boolean[]) AS c(a, b, fingerprint, is_candidate)
		ON CONFLICT (user_id, activity_id_a, activity_id_b) DO UPDATE
		SET fingerprint = EXCLUDED.fingerprint, is_candidate = EXCLUDED.is_candidate`,
		userID, a, b, fingerprints, isCandidate,
	); err != nil {
		return fmt.Errorf("store compared fusion pairs: %w", err)
	}
	return nil
}

// AnnounceNewFusionCandidates counts the candidates that were found since the
// last call, passes the number to notify unless it is 0, and returns it. Each
// candidate counts once, also when the pass that found it never ended; if
// notify fails they are left for the next call. Those the queue does not show
// are left out: dismissed ones and pairs that were grouped meanwhile.
func (db *DB) AnnounceNewFusionCandidates(ctx context.Context, userID string, notify func(tx pgx.Tx, count int) error) (int, error) {
	var n int
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			WITH taken AS (
				UPDATE fusion_candidates fc SET announced = true
				WHERE ctid = ANY (ARRAY(
					SELECT ctid FROM fusion_candidates
					WHERE user_id = $1 AND NOT announced
					FOR UPDATE SKIP LOCKED
				))
				RETURNING dismissed_at IS NULL AND NOT `+fusionPairInOneGroupSQL+` AS shown
			)
			SELECT count(*) FROM taken WHERE shown`, userID).Scan(&n); err != nil {
			return fmt.Errorf("count new fusion candidates: %w", err)
		}
		if n == 0 {
			return nil
		}
		return notify(tx, n)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
