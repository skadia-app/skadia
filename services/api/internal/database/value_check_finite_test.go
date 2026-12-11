package database

import (
	"encoding/json"
	"math"
	"testing"
)

// TestApplyActivityTotals_NonFiniteInputs: stored NaN/±Inf stream values and
// a NaN parsed file total are read as absent, so the totals write (which
// caches the check result as JSON) succeeds and the stored file values stay
// finite.
func TestApplyActivityTotals_NonFiniteInputs(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})

	// Float columns accept NaN and ±Inf; write them into a few stored rows.
	for _, set := range []struct{ col, val string }{
		{"altitude_m", "Infinity"},
		{"speed_ms", "NaN"},
		{"distance_m", "-Infinity"},
		{"lat", "NaN"},
	} {
		e.exec(`
			UPDATE activity_streams SET `+set.col+` = '`+set.val+`'::float8
			WHERE activity_id = $1 AND time IN (
				SELECT time FROM activity_streams WHERE activity_id = $1 ORDER BY time OFFSET 100 LIMIT 3)`, id)
	}

	file := vtPlausible(ref)
	nan := math.NaN()
	file.DistanceM = &nan
	inf := math.Inf(1)
	file.MaxSpeedMS = &inf
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{File: file}); err != nil {
		t.Fatalf("ApplyActivityTotals with non-finite inputs: %v", err)
	}

	c := e.cols(id)
	if c.DistanceM != nil || c.MaxSpeedMS != nil {
		t.Fatalf("non-finite file values stored: distance %v max speed %v", c.DistanceM, c.MaxSpeedMS)
	}
	if !vtNear(c.ElevationGainM, ref.Gain) {
		t.Fatalf("finite gain = %v, want %v", c.ElevationGainM, ref.Gain)
	}
	var raw []byte
	if err := e.pool.QueryRow(e.ctx, `SELECT result FROM activity_value_check_cache WHERE activity_id = $1`, id).Scan(&raw); err != nil {
		t.Fatalf("cached check result: %v", err)
	}
	if !json.Valid(raw) {
		t.Fatalf("cached check result is not JSON")
	}

	// A re-check of the stored values reads the same stream.
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{}); err != nil {
		t.Fatalf("re-check with non-finite stream values: %v", err)
	}
}
