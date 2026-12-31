package handler

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

// indoorFIT encodes a synthetic indoor ride without positions: after a warm-up
// hard and easy phases take turns, and the altitude rises evenly.
func indoorFIT(t *testing.T) []byte {
	t.Helper()
	const warmUpS, phaseS, durationS = 60, 50, 60 + 24*50
	fileID := mesgdef.NewFileId(nil)
	fileID.Type, fileID.Manufacturer, fileID.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, rvtStart
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for s := 0; s <= durationS; s++ {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = rvtStart.Add(time.Duration(s) * time.Second)
		rec.SetEnhancedAltitudeScaled(100 + float64(s)*0.25)
		rec.SetDistanceScaled(float64(s) * 3)
		rec.SetEnhancedSpeedScaled(3)
		rec.Power = 130
		if s >= warmUpS && (s-warmUpS)/phaseS%2 == 0 {
			rec.Power = 310
		}
		msgs = append(msgs, rec.ToMesg(nil))
	}
	s := mesgdef.NewSession(nil)
	s.StartTime, s.Timestamp = rvtStart, rvtStart.Add(durationS*time.Second)
	s.Sport, s.SubSport = typedef.SportCycling, typedef.SubSportIndoorCycling
	s.SetTotalElapsedTimeScaled(durationS)
	s.SetTotalTimerTimeScaled(durationS)
	s.SetTotalDistanceScaled(durationS * 3)
	msgs = append(msgs, s.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// Whatever recalculates an activity without GPS finds the same intervals and
// climbs, removes what needs positions and keeps no rule waiting for it.
func TestWithoutGPS_EveryRecomputeDetectsTheSame(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	id, _ := e.activity(indoorFIT(t))
	e.srDrain()
	// The scopes that work without map data.
	reprocess := func() { e.reprocess(id, "ascents", "intervals", "lifts", "segments") }
	reprocess()
	e.srDrain()
	type found struct{ Intervals, Climbs []string }
	detected := func() found {
		got := e.srSnapshot(id)
		return found{got.Intervals, got.Climbs}
	}
	want := detected()
	if len(want.Intervals) == 0 || len(want.Climbs) == 0 {
		t.Fatalf("a full reprocess found %d intervals and %d climbs", len(want.Intervals), len(want.Climbs))
	}
	queue := func(rebuild bool) {
		e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, rebuild_track_at)
			VALUES ($1, $2, CASE WHEN $3 THEN clock_timestamp() END)`, id, e.userID, rebuild)
		if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
			t.Fatal(err)
		}
		e.srDrain()
	}
	for name, recompute := range map[string]func(){
		"reprocess": reprocess,
		"backfill": func() {
			if err := e.h.backfillActivity(e.ctx, e.userID, id, nil, nil); err != nil {
				t.Fatal(err)
			}
		},
		"queue":                func() { queue(false) },
		"queue, track rebuilt": func() { queue(true) },
	} {
		t.Run(name, func(t *testing.T) {
			e.exec(`DELETE FROM activity_intervals WHERE activity_id = $1`, id)
			e.exec(`DELETE FROM activity_climbs WHERE activity_id = $1`, id)
			e.trStale(id)
			e.exec(`INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s) VALUES ($1, $2, $2::timestamptz + interval '1 minute', 60)`, id, rvtStart)
			e.exec(`UPDATE activities SET rule_unavailable_sources = $2 WHERE id = $1`, id,
				[]string{"stops", "ascents", "intervals", "lift", "summits", "borders", "surfaces"})
			recompute()
			if got := detected(); !reflect.DeepEqual(got, want) {
				t.Errorf("detected %+v, want %+v", got, want)
			}
			if n := e.srCount(`SELECT (SELECT count(*) FROM activity_stops WHERE activity_id = $1)
				+ (SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1)
				+ (SELECT count(*) FROM activity_enrichments WHERE activity_id = $1)
				+ (SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1)`, id); n != 0 {
				t.Errorf("%d results that need positions left", n)
			}
			if n := e.srCount(`SELECT cardinality(rule_unavailable_sources) FROM activities WHERE id = $1`, id); n != 0 {
				t.Errorf("rules still wait for %v", e.srRows(`SELECT rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
			}
			// The removed lift can have queued the activity again.
			e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
		})
	}

	t.Run("stream dedup", func(t *testing.T) {
		e.exec(`DELETE FROM activity_intervals WHERE activity_id = $1`, id)
		e.exec(`DELETE FROM activity_climbs WHERE activity_id = $1`, id)
		e.trStale(id)
		if err := e.h.recomputeDerivedFromStoredStreams(e.ctx, id, e.userID, "cycling", nil); err != nil {
			t.Fatal(err)
		}
		if got := detected(); !reflect.DeepEqual(got, want) {
			t.Errorf("detected %+v, want %+v", got, want)
		}
		if n := e.srCount(`SELECT (SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1)
			+ (SELECT count(*) FROM activity_enrichments WHERE activity_id = $1)
			+ (SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1)`, id); n != 0 {
			t.Errorf("%d results that need positions left", n)
		}
	})
}

// What is not detected, because it is switched off or not made for the sport,
// leaves its rule source as it was. A blocked one would keep rules waiting for
// good that applied to the activity before.
func TestWithoutGPS_DetectionThatDoesNotRunBlocksNothing(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	id, _ := e.activity(indoorFIT(t))
	e.srDrain()
	for name, change := range map[string]string{
		"water sport":  `UPDATE activities SET sport_type = 'swimming', sub_type = NULL WHERE user_id = $1`,
		"switched off": `UPDATE user_enrichment_settings SET enable_ascent_detection = false, enable_interval_detection = false WHERE user_id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			e.exec(`UPDATE activities SET sport_type = 'cycling', sub_type = NULL WHERE user_id = $1`, e.userID)
			e.exec(`UPDATE user_enrichment_settings SET enable_ascent_detection = true, enable_interval_detection = true WHERE user_id = $1`, e.userID)
			e.exec(change, e.userID)
			for _, before := range [][]string{{}, {"ascents", "intervals"}} {
				for path, recompute := range map[string]func() error{
					"queue": func() error {
						_, err := e.h.recomputeStreamDerived(e.ctx, database.DerivedRecomputeItem{ActivityID: id}, e.userID)
						return err
					},
					"backfill": func() error { return e.h.backfillActivity(e.ctx, e.userID, id, nil, nil) },
				} {
					e.exec(`UPDATE activities SET rule_unavailable_sources = $2 WHERE id = $1`, id, before)
					if err := recompute(); err != nil {
						t.Fatal(err)
					}
					if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND rule_unavailable_sources = $2`, id, before); n != 1 {
						t.Errorf("%s: unavailable sources %v, want %v", path, e.srRows(`SELECT rule_unavailable_sources::text FROM activities WHERE id = $1`, id), before)
					}
				}
			}
		})
	}
}

// Lifts left over from an earlier recording leave the activity and its count,
// without a second recompute and without touching a source it does not decide on.
func TestWithoutGPS_LeftoverLifts(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	id, _ := e.activity(indoorFIT(t))
	e.srDrain()

	t.Run("queue", func(t *testing.T) {
		e.trStale(id)
		if _, err := e.h.recomputeStreamDerived(e.ctx, database.DerivedRecomputeItem{ActivityID: id}, e.userID); err != nil {
			t.Fatal(err)
		}
		if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND COALESCE(lift_count, 0) = 0 AND rule_unavailable_sources = '{}'
			AND NOT EXISTS (SELECT 1 FROM activity_lift_candidates WHERE activity_id = $1)`, id); n != 1 {
			t.Errorf("lifts left, or sources unavailable: %v", e.srRows(`SELECT lift_count, rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
		}
		if n := e.srQueued(); n != 0 {
			t.Errorf("the recompute queued itself again")
		}
	})

	// The backfill leaves the streams and the lifts alone while the totals are
	// unknown. It must not make the totals available, nor block what it does not
	// look at, but removes what neither depends on.
	t.Run("backfill with unknown totals", func(t *testing.T) {
		e.trStale(id)
		e.exec(`UPDATE activities SET rule_unavailable_sources = '{laps,segments,stops,totals}' WHERE id = $1`, id)
		if err := e.h.backfillActivity(e.ctx, e.userID, id, nil, nil); err != nil {
			t.Fatal(err)
		}
		if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND rule_unavailable_sources = '{totals}'`, id); n != 1 {
			t.Errorf("unavailable sources %v, want only the totals", e.srRows(`SELECT rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
		}
	})
}

// What cannot be removed stays unavailable and does not hold back the rest. An
// activity that has GPS by now keeps its results.
func TestWithoutGPS_SettleKeepsWhatItCannotDecide(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id, _ := e.activity(indoorFIT(t))
	e.exec(`UPDATE activities SET rule_unavailable_sources = '{laps,segments}' WHERE id = $1`, id)
	failing := &database.DB{Pool: testdb.OpenFailing(t, "DELETE FROM activity_detected_laps")}
	settled, err := enrichment.SettleWithoutPositions(e.ctx, failing, e.userID, id, "laps", "segments")
	if !settled || err == nil {
		t.Errorf("settled = %t, error = %v, want the failed removal", settled, err)
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND rule_unavailable_sources = '{laps}'`, id); n != 1 {
		t.Errorf("unavailable sources %v, want only the laps", e.srRows(`SELECT rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
	}

	e.trStale(id)
	e.exec(`UPDATE activities SET has_gps = true WHERE id = $1`, id)
	if cleared, err := e.h.DB.ClearPositionResults(e.ctx, e.userID, id, "summits"); cleared || err != nil {
		t.Errorf("cleared = %t, %v for an activity with GPS", cleared, err)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1`, id); n != 1 {
		t.Error("the places of an activity with GPS were removed")
	}
}

// The whole of a multisport activity has no recording of its own, whether or not
// it says that its legs have GPS. That it shows no summit and no stop does not
// mean that there was none.
func TestWithoutGPS_MultisportWholeStaysUnknown(t *testing.T) {
	unknown := []string{"summits", "stops", "ascents", "intervals", "lift", "borders", "surfaces"}
	for name, hasGPS := range map[string]bool{"marked with GPS": true, "marked without GPS": false} {
		t.Run(name, func(t *testing.T) {
			h, userID, ids := multisportGroupTestHandler(t)
			parent, leg := ids[0], ids[1]
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := h.DB.Pool.Exec(t.Context(), sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`UPDATE activities SET sport_type = 'multisport', is_indoor = false, title = 'Original', has_gps = $2, rule_unavailable_sources = $3 WHERE id = $1`,
				parent, hasGPS, unknown)
			exec(`UPDATE activities SET parent_id = $2, has_gps = true WHERE id = $1`, leg, parent)
			exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, lat, lng)
				VALUES ($1, 'summit', 'Synthetic Peak', 'N', 990000000001, 1, 1)`, leg)
			exec(`INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s) VALUES ($1, now(), now() + interval '1 minute', 60)`, leg)
			t.Cleanup(func() {
				_, _ = h.DB.Pool.Exec(context.Background(), `UPDATE activities SET parent_id = NULL WHERE id = $1`, leg)
			})
			for _, field := range []string{"summit_count", "stop_count", "climb_count"} {
				exec(`INSERT INTO automation_rules (user_id, name, trigger_event, is_active, conditions, actions) VALUES ($1, $2, 'on_enrichment_complete', true,
					jsonb_build_array(jsonb_build_object('field', $2::text, 'op', 'eq', 'value', 0)), '[{"action":"set_name","params":{"template":"Changed"}}]')`, userID, field)
			}
			rules, err := h.DB.ListRules(t.Context(), userID)
			if err != nil || len(rules) != 3 {
				t.Fatalf("%d rules, %v", len(rules), err)
			}
			// The same rules apply to an activity of its own.
			var single string
			if err := h.DB.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, title, rule_unavailable_sources)
				VALUES ($1, 'running', now(), 'Original', $2) RETURNING id`, userID, unknown).Scan(&single); err != nil {
				t.Fatal(err)
			}
			for id, want := range map[string]string{parent: "Original", single: "Changed"} {
				if err := h.backfillActivity(t.Context(), userID, id, rules, nil); err != nil {
					t.Fatal(err)
				}
				var title string
				var left int
				if err := h.DB.Pool.QueryRow(t.Context(), `SELECT title, cardinality(ARRAY(SELECT unnest(rule_unavailable_sources) INTERSECT SELECT unnest($2::text[])))
					FROM activities WHERE id = $1`, id, unknown).Scan(&title, &left); err != nil {
					t.Fatal(err)
				}
				wantLeft := 0
				if id == parent {
					wantLeft = len(unknown)
				}
				if title != want || left != wantLeft {
					t.Errorf("title %q, want %q; %d detections unknown, want %d", title, want, left, wantLeft)
				}
			}
		})
	}
}
