package database

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ReapplyDEMToParsedStreamsTx on the synthetic hike of
// value_totals_gen_test.go, in this file's own longitude band.
const demReapplyLngShift = 21.9

// demReapplyUnpositioned is the range of rows without a position.
const demReapplyFrom, demReapplyN = 200, 10

// demReapplyParsed returns the parsed stream of the flat hike in this
// file's band, with the rows without a position.
func demReapplyParsed() []model.StreamPoint {
	pts, _ := demApplyFlatHike().points()
	for i := range pts {
		if i >= demReapplyFrom && i < demReapplyFrom+demReapplyN {
			pts[i].Lat, pts[i].Lng = nil, nil
			continue
		}
		pts[i].Lng = new(*pts[i].Lng + demReapplyLngShift)
	}
	return pts
}

// demReapplyActivity inserts an activity with the parsed stream and its
// plausible file values, the automatic corrections off.
func (e *vtEnv) demReapplyActivity() string {
	e.t.Helper()
	e.setSwitch(false)
	h := demApplyFlatHike()
	end := vtStart.Add(time.Duration(h.DurationS) * time.Second)
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit')
		RETURNING id`, e.user, vtStart, end, h.DurationS).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	if err := e.db.InsertStreams(e.ctx, id, demReapplyParsed()); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	e.apply(id, TotalsOptions{File: vtPlausible(vtReference(e.t, h))})
	return id
}

// demReapplyTile inserts a flat tile over the northern share (0–1] of the
// track; removed by the returned function or when the test ends.
func (e *vtEnv) demReapplyTile(elevation, share float64) (remove func()) {
	e.t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(10, $2::int, $3::float8, $4::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $5::float8, NULL))
		RETURNING rid`,
		"lidar_dr_"+uuid.NewString()[:8], int(math.Round(50*share)), vtLng0+demReapplyLngShift-0.005, vtLat0+0.045,
		elevation).Scan(&rid); err != nil {
		e.t.Fatalf("insert synthetic raster tile: %v", err)
	}
	remove = func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	}
	e.t.Cleanup(remove)
	return remove
}

// demReapplyRun runs the helper on freshly parsed points in a stream-locked
// transaction that is rolled back, and returns the points it left.
func (e *vtEnv) demReapplyRun(id string) (DEMStreamState, DEMRewriteStats, []model.StreamPoint) {
	e.t.Helper()
	pts := demReapplyParsed()
	var st DEMStreamState
	var stats DEMRewriteStats
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // nothing is written
	if err := LockActivityStreamsTx(e.ctx, tx, id); err != nil {
		e.t.Fatalf("lock: %v", err)
	}
	st, stats, err = e.db.ReapplyDEMToParsedStreamsTx(e.ctx, tx, id, pts)
	if err != nil {
		e.t.Fatalf("ReapplyDEMToParsedStreamsTx: %v", err)
	}
	return st, stats, pts
}

// demReapplyParsedKept fails unless every row carries its parsed altitude.
func demReapplyParsedKept(t *testing.T, got []model.StreamPoint) {
	t.Helper()
	want := demReapplyParsed()
	for i := range want {
		if got[i].AltitudeM == nil || *got[i].AltitudeM != *want[i].AltitudeM {
			t.Fatalf("row %d: altitude %v, want the parsed %.3f", i, got[i].AltitudeM, *want[i].AltitudeM)
		}
	}
}

// demReapplyDecision stores the user's dem decision through the elevation
// model rewrite on a full tile that is removed afterwards.
func (e *vtEnv) demReapplyDecision(id string) {
	e.t.Helper()
	remove := e.demReapplyTile(demApplyFlatElev, 1)
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		e.t.Fatalf("ApplyDEMElevation: %v", err)
	}
	remove()
	if el := e.rows(id)[valuecheck.MetricElevation]; vtDecision(el) != "user/dem" {
		e.t.Fatalf("decision %s, want user/dem", vtDecision(el))
	}
}

// Without a dem decision the parsed points stay as they are, even over a
// tile.
func TestReapplyDEMToParsedStreams_NoDecision(t *testing.T) {
	e := newVTEnv(t)
	id := e.demReapplyActivity()
	e.demReapplyTile(demApplyFlatElev, 1)
	st, stats, pts := e.demReapplyRun(id)
	if st != DEMStreamUnchanged || stats.GPSPoints != 0 || stats.Source != "none" {
		t.Fatalf("state %d stats %+v, want unchanged without a rewrite", st, stats)
	}
	demReapplyParsedKept(t, pts)
}

// A dem decision with full coverage rewrites every GPS row to the model and
// clears the altitude of rows without a position.
func TestReapplyDEMToParsedStreams_Applied(t *testing.T) {
	e := newVTEnv(t)
	id := e.demReapplyActivity()
	e.demReapplyDecision(id)
	e.demReapplyTile(demApplyFlatElev, 1)
	st, stats, pts := e.demReapplyRun(id)
	if st != DEMStreamApplied || stats.Uncovered != 0 || stats.Corrected != stats.GPSPoints || stats.Unpositioned != demReapplyN {
		t.Fatalf("state %d stats %+v, want applied on every GPS row", st, stats)
	}
	for i, p := range pts {
		positioned := p.Lat != nil
		if positioned && (p.AltitudeM == nil || *p.AltitudeM != demApplyFlatElev) {
			t.Fatalf("row %d: altitude %v, want the tile's %.1f", i, p.AltitudeM, demApplyFlatElev)
		}
		if !positioned && p.AltitudeM != nil {
			t.Fatalf("row %d without a position kept altitude %.1f", i, *p.AltitudeM)
		}
	}
}

// Partial coverage, no tile at all and a tile too far from every recorded
// altitude leave every row, including those without a position, at the
// parsed altitude: a partial rewrite is never stored.
func TestReapplyDEMToParsedStreams_Uncorrected(t *testing.T) {
	e := newVTEnv(t)
	id := e.demReapplyActivity()
	e.demReapplyDecision(id)

	for _, tc := range []struct {
		name      string
		elevation float64
		share     float64
		check     func(DEMRewriteStats) bool
	}{
		{"no tile", 0, 0, func(s DEMRewriteStats) bool { return s.Uncovered == s.GPSPoints && s.Corrected == 0 }},
		{"half covered", demApplyFlatElev, 0.5, func(s DEMRewriteStats) bool { return s.Uncovered > 0 && s.Corrected > 0 }},
		{"too far", demApplyFlatElev + 500, 1, func(s DEMRewriteStats) bool { return s.Uncovered == 0 && s.Corrected == 0 && s.Rejected > 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.share > 0 {
				defer e.demReapplyTile(tc.elevation, tc.share)()
			}
			st, stats, pts := e.demReapplyRun(id)
			if st != DEMStreamUncorrected || !tc.check(stats) || stats.GPSPoints != 3601-demReapplyN {
				t.Fatalf("state %d stats %+v, want uncorrected", st, stats)
			}
			demReapplyParsedKept(t, pts)
		})
	}

	// The dem_unavailable fallback is still the dem decision: the next
	// write with coverage applies the model.
	e.exec(`UPDATE activity_value_decisions SET reason_code = 'dem_unavailable' WHERE activity_id = $1 AND metric = 'elevation'`, id)
	e.demReapplyTile(demApplyFlatElev, 1)
	if st, _, _ := e.demReapplyRun(id); st != DEMStreamApplied {
		t.Fatalf("fallback row: state %d, want applied", st)
	}
}

// With a dem decision the helper locks the activity's decision rows before
// its caller's stream write updates the activity row, so the stream write
// and the totals call that follows keep the lock order stream lock →
// decision rows → activity row. Without one nothing is locked.
func TestReapplyDEMToParsedStreams_LocksDecisionRows(t *testing.T) {
	e := newVTEnv(t)
	id := e.demReapplyActivity()

	// locked reports whether the decision rows are locked while the helper's
	// transaction is open.
	locked := func() bool {
		t.Helper()
		tx, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(e.ctx) //nolint:errcheck // nothing is written
		if err := LockActivityStreamsTx(e.ctx, tx, id); err != nil {
			t.Fatalf("lock: %v", err)
		}
		if _, _, err := e.db.ReapplyDEMToParsedStreamsTx(e.ctx, tx, id, demReapplyParsed()); err != nil {
			t.Fatalf("ReapplyDEMToParsedStreamsTx: %v", err)
		}
		other, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer other.Rollback(e.ctx) //nolint:errcheck // nothing is written
		_, err = other.Exec(e.ctx, `
			SELECT 1 FROM activity_value_decisions WHERE activity_id = $1 FOR UPDATE NOWAIT`, id)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return true
		}
		if err != nil {
			t.Fatalf("probe lock: %v", err)
		}
		return false
	}

	if n := len(e.rows(id)); n == 0 {
		t.Fatal("no decision rows to probe")
	}
	if locked() {
		t.Fatal("decision rows locked without a dem decision")
	}
	e.demReapplyDecision(id)
	if !locked() {
		t.Fatal("decision rows not locked with a dem decision")
	}
}
