package database

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// storedTrainingLoadFilter selects the activities, aliased as a, that have a
// training load. The load can depend on the activity's day (daily resting heart
// rate), also for activities that do not count in the curve.
const storedTrainingLoadFilter = `a.computed_tss IS NOT NULL AND NOT ` + TrainingLoadPendingSQL

// TrainingLoadPendingSQL marks a computed load that cannot yet be used.
const TrainingLoadPendingSQL = `(a.rule_unavailable_sources && ARRAY['load','totals'])`

// TrainingLoadQueuedSQL marks a computed load that still counts although a new
// one is due: the activity waits for a recompute of its results, or all loads of
// the account are being renewed after a change of its thresholds. Every row of
// the queue counts, also one that waits for its time after a merge or a failure,
// and one that so far only re-checks the totals the load may depend on. A change
// of the sport is separate (activity_sport_changes), which the readers of the
// assistant cannot see.
const TrainingLoadQueuedSQL = `(EXISTS (SELECT FROM activity_derived_recompute_queue drq WHERE drq.activity_id = a.id)
	OR EXISTS (SELECT FROM background_jobs lrj
		WHERE lrj.user_id = a.user_id::text AND lrj.job_type = '` + JobTypeLoadRecompute + `' AND lrj.status = 'running'))`

// trainingLoadFilter selects the activities, aliased as a, whose load counts in
// the training load curve. The load of a multisport activity is that of its legs.
var trainingLoadFilter = storedTrainingLoadFilter + `
		  AND a.computed_tss > 0
		  AND ` + CountedUnitSQL(CountingLoad)

// ActivityDay returns the calendar day (YYYY-MM-DD) of startedAt in the
// activity's recorded zone, else in the account zone. An empty activityID
// selects the account zone. The training load curve uses the same rule.
func (db *DB) ActivityDay(ctx context.Context, userID, activityID string, startedAt time.Time) (string, error) {
	var day string
	err := db.withUnknownZones(ctx, userID, func(broken []string) error {
		return db.Pool.QueryRow(ctx, `
			SELECT `+activityLoadDaySQL("$3::timestamptz", "$4::text[]")+`::text
			FROM users u LEFT JOIN activities a
			  ON a.user_id = u.id AND a.id = NULLIF($2::text, '')::uuid
			WHERE u.id = $1`, userID, activityID, startedAt, broken).Scan(&day)
	})
	if err != nil {
		return "", fmt.Errorf("resolve activity day: %w", err)
	}
	return day, nil
}

// activityDayIn is the rule of ActivityDay for a start, a recorded zone and an
// account zone that the caller has read in tx. Only these two zones are
// checked: one that the database does not know counts as not recorded, for the
// account as UTC. Any other failure is returned.
func activityDayIn(ctx context.Context, tx pgx.Tx, startedAt time.Time, recorded, account *string) (string, error) {
	var zones []string
	if recorded != nil && *recorded != "" {
		zones = append(zones, *recorded)
	}
	if account != nil {
		zones = append(zones, *account)
	}
	unknown, err := unknownTimeZones(zones, func(zone string) error { return checkStoredTimeZone(ctx, tx, zone) })
	if err != nil {
		return "", fmt.Errorf("resolve activity day: %w", err)
	}
	var day string
	err = tx.QueryRow(ctx, `
		SELECT `+activityLoadDaySQL("$1::timestamptz", "$4::text[]")+`::text
		FROM (SELECT $2::text AS timezone) a CROSS JOIN (SELECT $3::text AS timezone) u`,
		startedAt, recorded, account, slices.AppendSeq([]string{}, maps.Keys(unknown))).Scan(&day)
	if err != nil {
		return "", fmt.Errorf("resolve activity day: %w", err)
	}
	return day, nil
}

// HasTrainingLoad reports whether the user's activity has a training load.
func (db *DB) HasTrainingLoad(ctx context.Context, userID, activityID string) (bool, error) {
	var has bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM activities a
		                WHERE a.id = $1 AND a.user_id = $2 AND `+storedTrainingLoadFilter+`)`,
		activityID, userID).Scan(&has); err != nil {
		return false, fmt.Errorf("check training load: %w", err)
	}
	return has, nil
}

// UpdateActivityTSS saves computed TSS metrics for a single activity.
// Parameters correspond to pmc.TSSResult fields; kept as primitives to avoid
// a circular import between the database and pmc packages.
func (db *DB) UpdateActivityTSS(ctx context.Context, userID, activityID string,
	computedTSS, computedNPW, computedNGPMps, computedIF, trimp *float64,
	tssMethod string,
) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			computed_tss = $2, computed_np_w = $3, computed_ngp_mps = $4,
			tss_method = $5, computed_if = $6, trimp = $7
		WHERE id = $1 AND user_id = $8
	`, activityID, computedTSS, computedNPW, computedNGPMps,
		tssMethod, computedIF, trimp, userID)
	return err
}

func (db *DB) GetPMCRange(ctx context.Context, userID string, from, to time.Time) ([]model.PMCDay, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT date::text, tss, ctl, atl, tsb, COALESCE(acwr_ra, 0) FROM pmc_daily
		 WHERE user_id = $1 AND date >= $2 AND date <= $3
		   AND sport_group = '__combined__'
		 ORDER BY date ASC`,
		userID, from, to,
	)
	if err != nil {
		return nil, fmt.Errorf("get pmc range: %w", err)
	}
	defer rows.Close()

	var days []model.PMCDay
	for rows.Next() {
		var d model.PMCDay
		if err := rows.Scan(&d.Date, &d.TSS, &d.CTL, &d.ATL, &d.TSB, &d.ACWRRA); err != nil {
			return nil, fmt.Errorf("scan pmc day: %w", err)
		}
		if d.CTL > 0 {
			d.ACWR = math.Round(d.ATL/d.CTL*100) / 100
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get pmc range: %w", err)
	}
	if days == nil {
		days = []model.PMCDay{}
	}
	return days, nil
}

// CombinedLoadSQL selects from pmc_daily the load over all sports for the last
// $2 days of user $1, up to today in the account zone $3. Without a row for
// today, the last day before it is the latest one. Whoever needs the current
// load or its history reads it through this: the stored curve goes on for 90
// days without training, and holds a row per sport for the same day.
const CombinedLoadSQL = `
		FROM pmc_daily
		WHERE user_id = $1::uuid AND sport_group = '__combined__'
		  AND date > (now() AT TIME ZONE $3)::date - $2::int
		  AND date <= (now() AT TIME ZONE $3)::date`

// GetPMCRangeAllSports returns all pmc_daily rows for the given range, including
// sport-specific rows (sport_group != '__combined__'). Used by the split_by_sport
// API parameter to populate per-sport series in the frontend.
func (db *DB) GetPMCRangeAllSports(ctx context.Context, userID string, from, to time.Time) ([]model.PMCDay, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT date::text, sport_group, tss, ctl, atl, tsb, COALESCE(acwr_ra, 0) FROM pmc_daily
		 WHERE user_id = $1 AND date >= $2 AND date <= $3
		 ORDER BY sport_group ASC, date ASC`,
		userID, from, to,
	)
	if err != nil {
		return nil, fmt.Errorf("get pmc range all sports: %w", err)
	}
	defer rows.Close()

	var days []model.PMCDay
	for rows.Next() {
		var d model.PMCDay
		if err := rows.Scan(&d.Date, &d.SportGroup, &d.TSS, &d.CTL, &d.ATL, &d.TSB, &d.ACWRRA); err != nil {
			return nil, fmt.Errorf("scan pmc day all sports: %w", err)
		}
		if d.CTL > 0 {
			d.ACWR = math.Round(d.ATL/d.CTL*100) / 100
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get pmc range all sports: %w", err)
	}
	if days == nil {
		days = []model.PMCDay{}
	}
	return days, nil
}

// ReplacePMCDays stores days as the user's whole training load curve. Days the
// stored curve had before and days lacks are gone afterwards; without days the
// curve is empty. Readers see either the old or the new curve.
func (db *DB) ReplacePMCDays(ctx context.Context, userID string, days []model.PMCDay) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("replace pmc days: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, `DELETE FROM pmc_daily WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("replace pmc days: clear: %w", err)
	}
	batch := &pgx.Batch{}
	for _, d := range days {
		sg := d.SportGroup
		if sg == "" {
			sg = "__combined__"
		}
		batch.Queue(
			`INSERT INTO pmc_daily (user_id, date, sport_group, tss, ctl, atl, tsb, acwr_ra)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			userID, d.Date, sg, d.TSS, d.CTL, d.ATL, d.TSB, d.ACWRRA,
		)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("replace pmc days: insert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("replace pmc days: commit: %w", err)
	}
	return nil
}

// DeterminePMCSportGroup maps a sport_type string to a coarse PMC sport group.
// PMC uses fewer buckets than the full sport taxonomy for statistical significance.
func DeterminePMCSportGroup(sportType string) string {
	switch sportType {
	case "snowshoeing", "floor_climbing":
		return "running"
	}

	key := sport.CategoryForSport(sportType).Key
	switch key {
	case "bike":
		return "cycling"
	case "run":
		return "running" // includes hiking, walking — PMC is intentionally coarser
	case "water":
		return "swimming"
	case "fitness":
		return "strength" // strength_training, fitness_equipment, hiit, yoga, pilates, etc.
	default:
		return "other"
	}
}

// GetDailyTSSBySport aggregates pre-computed TSS values per day and PMC sport group.
// Returns map[dateStr]map[sportGroup]totalTSS.
func (db *DB) GetDailyTSSBySport(ctx context.Context, userID string, from, to time.Time) (map[string]map[string]float64, error) {
	var days map[string]map[string]float64
	err := db.withUnknownZones(ctx, userID, func(broken []string) error {
		var err error
		days, err = db.dailyTSSBySport(ctx, userID, from, to, broken)
		return err
	})
	return days, err
}

func (db *DB) dailyTSSBySport(ctx context.Context, userID string, from, to time.Time, broken []string) (map[string]map[string]float64, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+activityLoadDaySQL("a.started_at", "$4::text[]")+` AS day,
		       a.sport_type,
		       COALESCE(SUM(a.computed_tss), 0) AS tss
		FROM activities a
		JOIN users u ON u.id = a.user_id
		WHERE a.user_id = $1
		  AND a.started_at >= $2 AND a.started_at < $3
		  AND `+trainingLoadFilter+`
		GROUP BY 1, 2
	`, userID, from, to, broken)
	if err != nil {
		return nil, fmt.Errorf("get daily tss by sport: %w", err)
	}
	defer rows.Close()

	result := make(map[string]map[string]float64)
	for rows.Next() {
		var day time.Time
		var sportType string
		var tss float64
		if err := rows.Scan(&day, &sportType, &tss); err != nil {
			return nil, fmt.Errorf("scan daily tss by sport: %w", err)
		}
		dateStr := day.Format("2006-01-02")
		sg := DeterminePMCSportGroup(sportType)
		if result[dateStr] == nil {
			result[dateStr] = make(map[string]float64)
		}
		result[dateStr][sg] += tss
	}
	return result, rows.Err()
}

// GetEarliestActivityDate returns the started_at of the user's oldest activity.
// Returns zero time if the user has no activities.
func (db *DB) GetEarliestActivityDate(ctx context.Context, userID string) (time.Time, error) {
	var t *time.Time
	err := db.Pool.QueryRow(ctx,
		`SELECT MIN(started_at) FROM activities WHERE user_id = $1`,
		userID,
	).Scan(&t)
	// The error first: without activities the query returns NULL, and callers
	// clear what they stored.
	if err != nil {
		return time.Time{}, fmt.Errorf("get earliest activity date: %w", err)
	}
	if t == nil {
		return time.Time{}, nil
	}
	return *t, nil
}
