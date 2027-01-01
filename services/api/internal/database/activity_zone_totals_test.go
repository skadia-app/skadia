package database

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// A device stores the time in zone of the activity, of each lap and of each
// segment lap. The analysis counts that time once.
func TestZoneTimeOfTheWholeActivity(t *testing.T) {
	const (
		session = `INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds)
			VALUES ($1, 'hr', 1, 120, 600), ($1, 'hr', 2, 140, 300)`
		laps = `WITH laps AS (INSERT INTO activity_laps (activity_id, message_index) VALUES ($1, 0), ($1, 1) RETURNING id, message_index)
			INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds, lap_id)
			SELECT $1, 'hr', zone, 100 + 20 * zone, CASE WHEN zone = 1 THEN 200 + 200 * message_index ELSE 150 END, id
			FROM laps, generate_series(1, 2) zone`
		segments = `WITH segment AS (INSERT INTO activity_segment_laps (activity_id, message_index) VALUES ($1, 0) RETURNING id)
			INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds, segment_lap_id)
			SELECT $1, 'hr', 1, 120, 90, id FROM segment`
		power = `INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds) VALUES ($1, 'power', 1, 900)`
		trim  = `INSERT INTO activity_edits (activity_id, user_id, edit_type) SELECT id, user_id, 'trim' FROM activities WHERE id = $1`
	)
	whole := map[int]int64{1: 600, 2: 300}
	for _, tc := range []struct {
		name string
		rows []string
		want map[int]int64
	}{
		{"activity only", []string{session}, whole},
		{"activity, laps and segment laps", []string{session, laps, segments}, whole},
		{"laps only", []string{laps}, whole},
		{"laps, and the activity only for another type", []string{laps, power}, whole},
		{"segment laps only", []string{segments}, nil},
		{"trimmed", []string{session, laps, trim}, whole},
		// Some of the laps can lie outside the part the activity shows.
		{"trimmed, laps only", []string{laps, trim}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newVTEnv(t)
			id := e.activity(vtAct{noStream: true})
			for _, sql := range tc.rows {
				e.exec(sql, id)
			}
			db := strictDB(t)
			ctx := dbaccount.As(t.Context(), e.user)

			rows, err := db.GetZoneDistribution(ctx, e.user, "hr", "year", OutingFilter{})
			if err != nil {
				t.Fatal(err)
			}
			got := map[int]int64{}
			for _, row := range rows {
				got[row.ZoneIndex] += row.TotalSeconds
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("seconds per zone = %v, want %v", got, tc.want)
			}
		})
	}
}
