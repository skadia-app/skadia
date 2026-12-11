package database

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// vtInput is the check input of a synthetic hike as the library sees it.
func vtInput(h vtHike) valuecheck.Input {
	pts, _ := h.points()
	return valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time}
}

func (e *vtEnv) dropStream(id string) {
	e.t.Helper()
	// Removes the rows without touching streams_rev, so the cached check
	// result still matches its key: any later stream read sees no rows.
	e.exec(`DELETE FROM activity_streams WHERE activity_id = $1`, id)
}

func (e *vtEnv) cachedSpeeds(id string) bool {
	e.t.Helper()
	var has bool
	if err := e.pool.QueryRow(e.ctx, `SELECT result ? 'speeds' FROM activity_value_check_cache WHERE activity_id = $1`, id).Scan(&has); err != nil {
		e.t.Fatalf("cache row: %v", err)
	}
	return has
}

func (e *vtEnv) stale(id string) bool {
	e.t.Helper()
	vc, err := e.db.GetActivityValueCheck(e.ctx, id)
	if err != nil || vc == nil {
		e.t.Fatalf("GetActivityValueCheck: %v %v", vc, err)
	}
	return vc.Stale
}

func relNear(a *float64, want float64) bool {
	return a != nil && math.Abs(*a-want) <= 1e-12*math.Abs(want)
}

func TestApplyActivityTotals_SpeedSummary(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)

	t.Run("gps: cache hit plans the max speed without the stream", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("decision %s", vtDecision(d))
		}
		c := e.cols(id)
		if c.MaxSpeedMS == nil || *c.MaxSpeedMS != ref.GPSMaxSpeed {
			t.Fatalf("max %v, want %v", c.MaxSpeedMS, ref.GPSMaxSpeed)
		}
		if !e.cachedSpeeds(id) || e.stale(id) {
			t.Fatal("cache without speed summary, or stale after the write")
		}
		e.dropStream(id)
		ch := e.apply(id, TotalsOptions{})
		if c2 := e.cols(id); ch.EffectiveChanged || c2.MaxSpeedMS == nil || *c2.MaxSpeedMS != ref.GPSMaxSpeed {
			t.Fatalf("cache hit read the stream: %+v max %v", ch, c2.MaxSpeedMS)
		}
		// Max-speed drift is reported on the detail read path.
		e.exec(`UPDATE activities SET max_speed_ms = 99 WHERE id = $1`, id)
		if !e.stale(id) {
			t.Fatal("max-speed drift not stale")
		}
	})

	t.Run("cache row without speed summary takes the stream once", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		e.exec(`UPDATE activity_value_check_cache SET result = result - 'speeds' WHERE activity_id = $1`, id)
		e.exec(`UPDATE activities SET max_speed_ms = 99 WHERE id = $1`, id)
		// The read path does not read the stream: the column stays.
		if e.stale(id) {
			t.Fatal("read path planned a max speed without summary")
		}
		e.apply(id, TotalsOptions{})
		if c := e.cols(id); c.MaxSpeedMS == nil || *c.MaxSpeedMS != ref.GPSMaxSpeed {
			t.Fatalf("stream fallback max %v, want %v", c.MaxSpeedMS, ref.GPSMaxSpeed)
		}
		if !e.cachedSpeeds(id) {
			t.Fatal("cache row not completed with the speed summary")
		}
		e.dropStream(id)
		if ch := e.apply(id, TotalsOptions{}); ch.EffectiveChanged {
			t.Fatalf("completed cache row read the stream: %+v", ch)
		}
	})

	t.Run("group with GPS", func(t *testing.T) {
		devA := vcDevice(t, e.ctx, e.pool, e.user)
		devB := vcDevice(t, e.ctx, e.pool, e.user)
		own := e.activity(vtAct{deviceID: devA})
		sh := h
		sh.SpeedMS = 1.4
		sib := e.activity(vtAct{deviceID: devB, hike: sh})
		sibRef := vtReference(t, sh)
		var groupID string
		if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
			t.Fatalf("group: %v", err)
		}
		e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
		        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
		e.apply(own, TotalsOptions{File: vtPlausible(ref)})
		e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
		want := maxSpeedFor(vtInput(h), false, valuecheck.SourceGroup, sibRef.GPS)
		c := e.cols(own)
		if want == nil || !relNear(c.MaxSpeedMS, *want) || !vtNear(c.DistanceM, sibRef.GPS) {
			t.Fatalf("group max %v, want %v", c.MaxSpeedMS, want)
		}
		e.dropStream(own)
		ch := e.apply(own, TotalsOptions{})
		if c2 := e.cols(own); ch.EffectiveChanged || *c2.MaxSpeedMS != *c.MaxSpeedMS {
			t.Fatalf("group cache hit: %+v max %v", ch, c2.MaxSpeedMS)
		}
		if e.stale(own) {
			t.Fatal("group stale after the write")
		}
	})
}

// A group distance on a stream without GPS scales the device distance.
// Eligibility makes the distance of a stream without fixes unknown in
// every real combination of flags (a water sport without GPS is a pool
// swim), so the check offers no candidate there today; the plan path is
// tested on a library result with the open-water flag alone.
func TestPlanActivityTotals_SpeedSummaryGroupWithoutGPS(t *testing.T) {
	h := vtDefaultHike()
	h.NoGPS = true
	in := vtInput(h)
	sibID := "00000000-0000-0000-0000-0000000000b2"
	const sibTotal = 5200.0
	span := valuecheck.TimeRange{Start: in.Start, End: in.End}
	res := valuecheck.Check(valuecheck.CheckInput{
		Input: in,
		File:  valuecheck.FileValues{DistanceM: new(4000.0), MovingTimeS: new(3000.0)},
		Flags: valuecheck.ActivityFlags{OpenWater: true},
		Siblings: []valuecheck.Sibling{{
			ActivityID: sibID, GPSDistanceM: sibTotal, GPSQuality: valuecheck.TierGood, GPSCoverage: 1, Span: span,
			Recording: valuecheck.RecordingFingerprint{DeviceID: "dev-b", Timestamps: []time.Time{span.Start}},
		}},
	})
	if res.GPS.FixCount != 0 || res.Speeds == nil || res.Speeds.DeviceMaxMS == nil {
		t.Fatalf("fixture: fixes %d summary %+v", res.GPS.FixCount, res.Speeds)
	}
	st := totalsState{
		Rows:      map[valuecheck.Metric]valueRow{},
		Decisions: map[valuecheck.Metric]*valueDecision{},
		File: totalsFile{
			Distance:   fileMetric{Value: new(4000.0), Origin: model.OriginDeviceSession},
			MovingTime: fileMetric{Value: new(3000.0), Origin: model.OriginDeviceSession},
		},
		UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sibID},
	}
	p, err := planActivityTotals(st, &res, nil, totalsSettings{AutoCorrection: true})
	if err != nil {
		t.Fatal(err)
	}
	if d := p.Metrics[valuecheck.MetricDistance]; d.Effective != valuecheck.SourceGroup || !vtNear(d.Value, sibTotal) {
		t.Fatalf("distance plan %+v", d)
	}
	want := maxSpeedFor(in, false, valuecheck.SourceGroup, sibTotal)
	if p.NeedsStream || want == nil || !relNear(p.Columns.MaxSpeedMS, *want) {
		t.Fatalf("max %v want %v, needs stream %t", p.Columns.MaxSpeedMS, want, p.NeedsStream)
	}
	// Device distance at 1.3 m/s scaled to the sibling's total.
	if _, total := h.points(); math.Abs(*want-1.3*sibTotal/total) > 0.05 {
		t.Fatalf("reference max %v, want ≈ %v", *want, 1.3*sibTotal/total)
	}

	// Without the summary (a cache row from before) the plan asks for the
	// stream and keeps the column.
	res.Speeds = nil
	st.Columns.MaxSpeedMS = new(7.0)
	p, err = planActivityTotals(st, &res, nil, totalsSettings{AutoCorrection: true})
	if err != nil || !p.NeedsStream || !vtNear(p.Columns.MaxSpeedMS, 7) {
		t.Fatalf("plan without summary: %v needs stream %t max %v", err, p.NeedsStream, p.Columns.MaxSpeedMS)
	}
}
