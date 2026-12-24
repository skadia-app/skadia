package analytics

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The ML unit job has no migrated database. Exercise the worker's actual SQL
// here alongside the rest of the schema-backed tests.
func TestClusteringQuery(t *testing.T) {
	query, err := os.ReadFile("../../../ml/analytics/clustering.sql")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	for _, tc := range []struct {
		name                  string
		manual, detected, age *int
		want                  int
	}{
		{"manual", new(195), new(190), new(41), 195},
		{"detected", nil, new(190), new(41), 190},
		{"formula", nil, nil, new(41), 179},
		{"fallback", nil, nil, nil, 220},
	} {
		uid := uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, username, locale, max_hr_bpm, max_hr_detected_bpm, birth_date)
 VALUES ($1, $2, 'fr', $3, $4, CURRENT_DATE - make_interval(years => $5))`, uid, "cluster-"+uid, tc.manual, tc.detected, tc.age); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO activities (user_id, sport_type, title, started_at, elapsed_time_s, moving_time_s, avg_heart_rate)
 VALUES ($1, 'running', 'Sample', now(), 3600, 60, 130), ($1, 'running', 'Empty', now(), 0, 0, 0)`, uid); err != nil {
			t.Fatal(err)
		}

		// A merged recording and its hidden source are one sample.
		if _, err := tx.Exec(ctx, `WITH merged AS (SELECT id FROM activities WHERE user_id = $1 AND title = 'Sample'),
 source AS (INSERT INTO activities (user_id, sport_type, title, started_at, elapsed_time_s, parent_id)
  SELECT $1, 'running', 'Source', now(), 3600, id FROM merged RETURNING id)
 INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
 SELECT merged.id, source.id, 'gps', $1 FROM merged, source`, uid); err != nil {
			t.Fatal(err)
		}

		// An activity left out of the statistics is no sample.
		if _, err := tx.Exec(ctx, `INSERT INTO activities (user_id, sport_type, title, started_at, elapsed_time_s, exclude_from_stats)
 VALUES ($1, 'running', 'Excluded', now(), 7200, true)`, uid); err != nil {
			t.Fatal(err)
		}

		// The legs of a multisport activity are samples, the whole and the
		// change between them are none.
		if _, err := tx.Exec(ctx, `WITH whole AS (INSERT INTO activities (user_id, sport_type, title, started_at, elapsed_time_s)
  VALUES ($1, 'multisport', 'Duathlon', now(), 5400) RETURNING id)
 INSERT INTO activities (user_id, sport_type, title, started_at, elapsed_time_s, parent_id)
 SELECT $1, leg.sport, 'Leg', now(), leg.elapsed, whole.id FROM whole, (VALUES ('running', 1500), ('transition', 9000), ('cycling', 2400)) leg(sport, elapsed)`, uid); err != nil {
			t.Fatal(err)
		}

		var count, maxHR, elapsed int
		var locale string
		if err := tx.QueryRow(ctx, `SELECT count(*), max(max_hr), max(elapsed_s), max(locale) FROM (`+string(query)+`) AS samples`, uid).Scan(&count, &maxHR, &elapsed, &locale); err != nil {
			t.Fatal(err)
		}
		if count != 3 || elapsed != 3600 || maxHR != tc.want || locale != "fr" {
			t.Fatalf("%s: got %d samples, duration %d, max HR %d, locale %q", tc.name, count, elapsed, maxHR, locale)
		}
	}
}
