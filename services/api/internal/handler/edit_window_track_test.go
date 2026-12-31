package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func ewtAt(second int) *time.Time { return new(rvtStart.Add(time.Duration(second) * time.Second)) }

func (e *rvtEnv) ewtTrim(id string, from, to int) {
	e.t.Helper()
	if ok, err := e.h.recordTrim(e.ctx, id, e.userID, ewtAt(from), ewtAt(to), activityedit.TrimReplace); err != nil || !ok {
		e.t.Fatalf("trim to %d–%d: %v, %v", from, to, ok, err)
	}
}

// ewtShadowFS refuses edit sidecars (best effort in the handler).
type ewtShadowFS struct{ rvtShadowFS }

func (ewtShadowFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, errors.New("no edit sidecars in this test")
}

func (e *rvtEnv) ewtSplit(id string, at int) string {
	e.t.Helper()
	e.h.ShadowFS = ewtShadowFS{e.fs}
	rec := e.stsPostSplit(id, *ewtAt(at), false)
	var resp struct {
		NewActivityID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusCreated {
		e.t.Fatalf("split: %d %s", rec.Code, rec.Body)
	}
	return resp.NewActivityID
}

func (e *rvtEnv) ewtDiscard(id string) {
	e.t.Helper()
	r := chi.NewRouter()
	r.Delete("/{id}", e.h.DeleteActivityEdits)
	req := httptest.NewRequest(http.MethodDelete, "/"+id, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), e.userID, false)))
	if rec.Code != http.StatusNoContent {
		e.t.Fatalf("discard: %d %s", rec.Code, rec.Body)
	}
}

// ewtRecording is a recording with perSecond track vertices for each second.
type ewtRecording struct {
	fit       []byte
	points    []model.TrackPoint
	perSecond int
}

// ewtTrack checks that the track holds exactly the vertices of the seconds
// from to to, without those between two fixes unless dense, and that the
// columns and the heatmap agree with it.
func (e *rvtEnv) ewtTrack(what, id string, rec ewtRecording, from, to int, dense, heatmap bool) {
	e.t.Helper()
	step := rec.perSecond
	if dense {
		step = 1
	}
	var want []model.TrackPoint
	for i := from * rec.perSecond; i <= to*rec.perSecond; i += step {
		want = append(want, rec.points[i])
	}
	var got []byte
	var high, ends bool
	var n int
	if err := e.pool.QueryRow(e.ctx, `
		SELECT ST_AsBinary(t.track_full), t.is_high_rate, t.point_count,
		       a.has_gps AND a.start_location = ST_StartPoint(t.track_full) AND a.end_location = ST_EndPoint(t.track_full)
		FROM activity_tracks t JOIN activities a ON a.id = t.activity_id WHERE a.id = $1`, id).Scan(&got, &high, &n, &ends); err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
	line, err := geo.MarshalWKB(geo.LineStringFromLatLng(want, func(p model.TrackPoint) (float64, float64) { return p.Lat, p.Lng }))
	if err != nil {
		e.t.Fatal(err)
	}
	if !bytes.Equal(got, line) || n != len(want) || high != (dense && rec.perSecond > 1) {
		e.t.Errorf("%s: track with %d points (high rate %v) is not second %d to %d (%d points)", what, n, high, from, to, len(want))
	}
	if !ends {
		e.t.Errorf("%s: has_gps or the endpoints do not match the track", what)
	}
	if heatmap && e.srCount(`SELECT count(*) FROM heatmap_lines h JOIN activity_tracks t USING (activity_id)
		WHERE activity_id = $1 AND ST_Covers(ST_Expand(ST_Envelope(t.track_full), 1e-6), h.geom)`, id) != 1 {
		e.t.Errorf("%s: heatmap does not match the track", what)
	}
}

// newEWTEnv is newTREnv without the detection of lifts, which takes seconds
// for its steady climb.
func newEWTEnv(t *testing.T) (*rvtEnv, string) {
	e, id := newTREnv(t)
	e.exec(`UPDATE user_enrichment_settings SET enable_lift_detection = false WHERE user_id = $1`, e.userID)
	return e, id
}

// Whatever changes the points or the shown part of a recording leaves a track
// of exactly that part, at once and after the background job.
func TestTrackFollowsEditWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  ewtRecording
		end  int
	}{
		{"normal", ewtRecording{fit: rvtFIT(t, 100), perSecond: 1}, rvtDurationS},
		{"high rate", ewtRecording{fit: highRateFIT(t, rvtStart, 40), perSecond: 2}, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRVTEnv(t)
			e.srCleanupJobs()
			e.setSwitch(false)
			data, err := fitimport.ParseFIT(bytes.NewReader(tc.rec.fit), "sample.fit")
			if err != nil {
				t.Fatal(err)
			}
			rec := tc.rec
			rec.points = data.TrackPoints
			if len(rec.points) != tc.end*rec.perSecond+1 {
				t.Fatalf("thin fixture: %d positions", len(rec.points))
			}
			id, _ := e.activity(rec.fit)
			e.srDrain()
			e.ewtTrack("import", id, rec, 0, tc.end, true, false)
			whole := e.srRows(`SELECT encode(ST_AsEWKB(track_full), 'hex') FROM activity_tracks WHERE activity_id = $1`, id)[0]

			e.ewtTrim(id, 5, 30)
			e.ewtTrack("trim", id, rec, 5, 30, true, false)
			e.srDrain()
			e.ewtTrack("trim, job", id, rec, 5, 30, true, true)
			if e.srQueued() != 0 {
				t.Error("the job queued itself again")
			}

			// A track from before this rule shows the whole recording.
			e.exec(`UPDATE activity_tracks SET track_full = $2::geometry, is_high_rate = $3 WHERE activity_id = $1`, id, whole, rec.perSecond > 1)
			e.trQueueRebuild(id)
			e.srDrain()
			e.ewtTrack("older track", id, rec, 5, 30, true, true)

			e.reprocess(id, "streams", "metrics")
			e.ewtTrack("reprocess", id, rec, 5, 30, true, false)

			// Removing a fix also removes the vertices next to it.
			edit := editor.Edit{Type: editor.EditTypeGPSOutlierSmooth, Method: "remove", Timestamps: []string{ewtAt(10).Format(time.RFC3339)}}
			if err := e.h.applySidecarEdits(e.ctx, id, e.userID, &editor.EditSidecar{Edits: []editor.Edit{edit}}); err != nil {
				t.Fatal(err)
			}
			if n := e.srCount(`SELECT count(*) FROM activity_tracks WHERE activity_id = $1 AND ST_NPoints(track_full) = $2
				AND ST_Y(ST_StartPoint(track_full)) = $3 AND ST_Y(ST_EndPoint(track_full)) = $4`, id,
				25*rec.perSecond+1-(2*rec.perSecond-1), rec.points[5*rec.perSecond].Lat, rec.points[30*rec.perSecond].Lat); n != 1 {
				t.Errorf("GPS edit: track is not the edited part")
			}
			e.reprocess(id, "streams", "metrics")
			e.srDrain()

			part2 := e.ewtSplit(id, 20)
			e.ewtTrack("part 1", id, rec, 5, 20, true, false)
			e.ewtTrack("part 2", part2, rec, 20, 30, true, false)
			e.srDrain()
			e.ewtTrack("part 1, job", id, rec, 5, 20, true, true)
			e.ewtTrack("part 2, job", part2, rec, 20, 30, true, true)

			if _, err := e.h.DB.RebuildActivityTrack(e.ctx, id); err != nil {
				t.Fatal(err)
			}
			e.ewtTrack("rebuild from streams", id, rec, 5, 20, false, false)
			if err := e.h.DB.EnsureActivityTrack(e.ctx, id); err != nil {
				t.Fatal(err)
			}
			e.ewtTrack("ensure", id, rec, 5, 20, false, false)

			e.ewtDiscard(id)
			e.ewtTrack("discard", id, rec, 0, 20, false, false)
			e.srDrain()
			e.ewtTrack("discard, job", id, rec, 0, 20, false, true)
			e.reprocess(id, "streams", "metrics")
			e.ewtTrack("discard, reprocess", id, rec, 0, 20, true, false)
		})
	}
}

// A part without positions keeps nothing that needs a track. Discarding the
// trim brings everything back.
func TestTrimToPartWithoutPositions(t *testing.T) {
	e, id := newEWTEnv(t)
	e.ecSegment(300, 1200)
	e.trQueueRebuild(id)
	e.srDrain()
	before := e.srSnapshot(id)
	if len(before.Efforts) != 1 || len(before.Climbs) == 0 {
		t.Fatalf("thin fixture: %+v", before)
	}
	// One position is not enough for a track.
	e.exec(`UPDATE activity_streams SET lat = NULL, lng = NULL WHERE activity_id = $1 AND time > $2 AND time <= $3`, id, ewtAt(2000), ewtAt(2600))

	e.ewtTrim(id, 2000, 2600)
	none := func(what string) {
		t.Helper()
		if n := e.srCount(`SELECT (SELECT count(*) FROM activity_tracks WHERE activity_id = $1)
			+ (SELECT count(*) FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL)
			+ (SELECT count(*) FROM activities WHERE id = $1 AND (has_gps OR start_location IS NOT NULL OR end_location IS NOT NULL))`, id); n != 0 {
			t.Errorf("%s: track, efforts or position left", what)
		}
	}
	none("trim")
	e.srDrain()
	none("trim, job")
	if got := e.srSnapshot(id); len(got.Efforts)+len(got.Climbs)+len(got.Stops)+len(got.Laps)+len(got.Intervals) != 0 {
		t.Errorf("results without a track: %+v", got)
	}

	e.ewtDiscard(id)
	e.srDrain()
	got := e.srSnapshot(id)
	if !slices.Equal(got.Efforts, before.Efforts) || len(got.Climbs) == 0 {
		t.Errorf("after the discard: %+v, want %+v", got, before)
	}
	if n := e.srCount(`SELECT count(*) FROM activities a JOIN activity_tracks t ON t.activity_id = a.id WHERE a.id = $1 AND a.has_gps AND t.point_count = $2`,
		id, rvtDurationS+1-600); n != 1 {
		t.Error("the discard did not restore the track")
	}
}

// An effort in a cut-off part was driven where others must not see it. Once
// the track is cut, nothing would tell; so it goes in the same transaction.
func TestTrimRetiresEffortsOutsideWindow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to int
	}{
		{"cut off", 1300, 3000},
		{"partly cut off", 600, 3000},
		{"cut off at the end", 0, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, id := newEWTEnv(t)
			pts, _ := rvtTrack()
			seg := e.ecSegment(300, 1200)
			zone, _, err := e.h.DB.CreatePrivacyZone(e.ctx, e.userID, "Zone", pts[1100].lat, pts[1100].lng, 100, model.DefaultPrivacyZoneColor, "circle", nil)
			if err != nil || zone == nil {
				t.Fatalf("zone: %v", err)
			}
			e.exec(`DELETE FROM segment_effort_zone_checks WHERE user_id = $1`, e.userID)
			e.trQueueRebuild(id)
			e.srDrain()
			visible := func(what string) {
				t.Helper()
				if n := e.srCount(`SELECT count(*) FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL AND NOT in_privacy_zone`, id); n != 0 {
					t.Errorf("%s: effort visible to others", what)
				}
				if n := e.srCount(`SELECT count(*) FROM activity_tracks t, user_privacy_zones z WHERE t.activity_id = $1 AND z.user_id = $2
					AND ST_Length(ST_Intersection(t.track_public, skadia_privacy_zones_geom($2))::geography) > 1`, id, e.userID); n != 0 {
					t.Errorf("%s: public track in the zone", what)
				}
			}
			// The job of the edit renews the owner's lines.
			heatmap := func(what string) {
				t.Helper()
				if n := e.srCount(`SELECT count(*) FROM heatmap_lines h JOIN activity_tracks t USING (activity_id)
					WHERE activity_id = $1 AND ST_OrderingEquals(h.geom, t.track_full)`, id); n != 1 {
					t.Errorf("%s: the owner's heatmap is not the shown track", what)
				}
			}
			inZone := func(what string, want int) {
				t.Helper()
				if n := e.srCount(`SELECT count(*) FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL AND in_privacy_zone`, id); n != want {
					t.Errorf("%s: %d efforts in the zone, want %d", what, n, want)
				}
			}
			visible("before")
			heatmap("before")
			inZone("before", 1)

			e.ewtTrim(id, tc.from, tc.to)
			visible("trim")
			inZone("trim", 0)
			if n := e.srCount(`SELECT count(*) FROM segment_effort_zone_checks WHERE user_id = $1 AND segment_id = $2 AND ranks_due AND NOT hold`, e.userID, seg); n != 1 {
				t.Error("counts of the segment not queued")
			}
			e.srDrain()
			visible("trim, job")
			heatmap("trim, job")
			inZone("trim, job", 0)

			e.ewtDiscard(id)
			visible("discard")
			e.srDrain()
			visible("discard, job")
			heatmap("discard, job")
			inZone("discard, job", 1)
		})
	}
}

// Results of one part contain nothing from the other.
func TestSplitSeparatesTrackResults(t *testing.T) {
	e, id := newEWTEnv(t)
	first, second := e.ecSegment(300, 1200), e.ecSegment(2200, 3000)
	e.trQueueRebuild(id)
	e.srDrain()
	efforts := func(id string) []string {
		return e.srRows(`SELECT segment_id::text FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL`, id)
	}
	if n := len(efforts(id)); n != 2 {
		t.Fatalf("thin fixture: %d efforts", n)
	}
	pts, _ := rvtTrack()
	zone, _, err := e.h.DB.CreatePrivacyZone(e.ctx, e.userID, "Zone", pts[2600].lat, pts[2600].lng, 100, model.DefaultPrivacyZoneColor, "circle", nil)
	if err != nil || zone == nil {
		t.Fatalf("zone: %v", err)
	}
	e.trStale(id)
	// The user's word on a lift goes with the part that has the lift.
	e.exec(`UPDATE activity_lift_candidates SET started_at = started_at + interval '40 minutes', ended_at = ended_at + interval '40 minutes' WHERE activity_id = $1`, id)
	for _, l := range []struct {
		at                  int
		confirmed, rejected bool
	}{{600, true, false}, {900, false, true}, {1700, true, false}, {3000, false, true}, {3300, false, false}} {
		e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed, rejected_by_user)
			VALUES ($1, $2, $3, 200, 100, 0, 200, 'high', $4, $5)`, id, ewtAt(l.at), ewtAt(l.at+200), l.confirmed, l.rejected)
	}
	part2 := e.ewtSplit(id, 1800)
	e.srDrain()

	if got := e.srRows(`SELECT format('%s in zone %s', activity_id = $1, in_privacy_zone) FROM segment_efforts
		WHERE activity_id IN ($1, $2) AND superseded_at IS NULL ORDER BY started_at`, id, part2); !slices.Equal(got, []string{"t in zone f", "f in zone t"}) {
		t.Errorf("efforts in the zone: %v", got)
	}
	for part, want := range map[string][]string{id: {"600 confirmed", "900 rejected", "3000 rejected"}, part2: {"2400 confirmed", "3000 rejected"}} {
		if got := e.srRows(`SELECT extract(epoch FROM started_at - $2::timestamptz)::int || CASE WHEN rejected_by_user THEN ' rejected' WHEN confirmed THEN ' confirmed' ELSE ' open' END
			FROM activity_lift_candidates WHERE activity_id = $1 ORDER BY started_at`, part, rvtStart); !slices.Equal(got, want) {
			t.Errorf("lifts %v, want %v", got, want)
		}
		if n := e.srCount(`SELECT lift_count FROM activities WHERE id = $1`, part); n != 1 {
			t.Errorf("%d lifts counted, want the confirmed one", n)
		}
	}

	if got := efforts(id); !slices.Equal(got, []string{first}) {
		t.Errorf("part 1 has efforts on %v, want %s", got, first)
	}
	if got := efforts(part2); !slices.Equal(got, []string{second}) {
		t.Errorf("part 2 has efforts on %v, want %s", got, second)
	}
	if n := e.srCount(`SELECT (SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1 AND name = 'Synthetic Peak') +
		(SELECT count(*) FROM activity_enrichments WHERE activity_id = $1 AND type = 'synthetic') +
		(SELECT count(*) FROM activities WHERE id = $1 AND ('ZZ' = ANY(visited_country_codes) OR start_city IS NOT NULL))`, id); n != 0 {
		t.Errorf("%d results without support left on part 1", n)
	}
	for part, want := range map[string][2]time.Time{id: {*ewtAt(0), *ewtAt(1800)}, part2: {*ewtAt(1800), *ewtAt(rvtDurationS)}} {
		pts, err := enrichment.GetEnrichmentStream(e.ctx, e.h.DB, e.userID, part)
		if err != nil || len(pts) != 1801 || !pts[0].Time.Equal(want[0]) || !pts[1800].Time.Equal(want[1]) {
			t.Errorf("surfaces and lifts read %d points, err %v; want %s to %s", len(pts), err, want[0], want[1])
		}
		if n := e.srCount(`SELECT count(*) FROM heatmap_lines h JOIN activity_tracks t USING (activity_id)
			WHERE activity_id = $1 AND t.point_count = 1801 AND ST_Covers(ST_Expand(ST_Envelope(t.track_full), 1e-6), h.geom)`, part); n == 0 {
			t.Errorf("heatmap of a part does not match its track")
		}
	}
}

// A recording that does not count because another one of its trip does stays
// out of the totals with both parts of a split.
func TestSplitOfSecondaryRecording(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		secondary, automatic bool
	}{{"secondary", true, false}, {"primary", false, false}, {"secondary by the automatic rule", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			secondary := tc.secondary
			e, id := newEWTEnv(t)
			var other string
			if err := e.pool.QueryRow(e.ctx, `
				INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, distance_m, source)
				SELECT user_id, sport_type, started_at, ended_at, elapsed_time_s, distance_m, 'gpx'
				FROM activities WHERE id = $1 RETURNING id`, id).Scan(&other); err != nil {
				t.Fatal(err)
			}
			primary := id
			if secondary {
				primary = other
			}
			if tc.automatic {
				primary = ""
				e.exec(`UPDATE activities SET avg_heart_rate = 120, avg_power_w = 150, has_gps = true, avg_temperature_c = 10, avg_cadence = 80, elevation_gain_m = 100 WHERE id = $1`, other)
			}
			group, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{id, other}, primary, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.automatic {
				// Trimmed since: the rule would now choose one of the parts.
				e.exec(`UPDATE activities SET ended_at = started_at + interval '15 minutes' WHERE id = $1`, other)
			}

			part2 := e.ewtSplit(id, 1800)
			e.srDrain()

			wantCounting, wantMembers := []string{id, part2}, []string{id, other}
			if secondary {
				wantCounting, wantMembers = []string{other}, []string{id, other, part2}
			}
			slices.Sort(wantCounting)
			slices.Sort(wantMembers)
			if got := e.srRows(`SELECT id::text FROM activities WHERE user_id = $1 AND NOT is_group_secondary ORDER BY id::text`, e.userID); !slices.Equal(got, wantCounting) {
				t.Errorf("%v count, want %v", got, wantCounting)
			}
			if got := e.srRows(`SELECT activity_id::text FROM recording_group_members WHERE group_id = $1 ORDER BY activity_id::text`, group.ID); !slices.Equal(got, wantMembers) {
				t.Errorf("members %v, want %v", got, wantMembers)
			}
			if after, err := e.h.DB.GetRecordingGroup(e.ctx, group.ID); err != nil || after == nil || after.PrimaryChoice != group.PrimaryChoice {
				t.Errorf("group %+v, %v; want the primary still chosen by %q", after, err, group.PrimaryChoice)
			}
			if got := e.srRows(`SELECT enrichment_status FROM activities WHERE id = $1`, part2); !slices.Equal(got, []string{"complete"}) {
				t.Errorf("part 2 has enrichment status %v", got)
			}
		})
	}
}

func TestSplitOfSecondaryInheritsSportComparison(t *testing.T) {
	for _, mode := range []string{"corrected", "refined by rule"} {
		t.Run(mode, func(t *testing.T) {
			e, id := newEWTEnv(t)
			db := e.h.DB
			primary := insertMinimalActivity(t, db, e.userID)
			corrected := mode == "corrected"
			e.exec(`UPDATE activities SET sport_type='cycling',sub_type=NULL,sport_type_is_manual=false,
				is_electric=(id=$1 OR $3),is_indoor=false WHERE id IN ($1,$2)`, primary, id, corrected)
			group := mergeTestGroup(t, db, e.userID, []string{primary, id})
			reconcile := func() {
				t.Helper()
				if err := db.ReconcileRecordingSports(e.ctx, e.userID, group); err != nil {
					t.Fatal(err)
				}
			}
			reconcile()
			if corrected {
				if _, err := db.UpdateActivity(e.ctx, id, e.userID, &model.ActivityUpdate{IsElectric: new(false)}); err != nil {
					t.Fatal(err)
				}
			}
			part := e.ewtSplit(id, 1800)
			e.srDrain()
			reconcile()
			arrival := insertMinimalActivity(t, db, e.userID)
			e.exec(`UPDATE activities SET sub_type='mountain',is_electric=true WHERE id=$1`, arrival)
			if added, err := db.JoinRecordingGroup(e.ctx, e.userID, group, arrival); err != nil || !added {
				t.Fatalf("join: %t %v", added, err)
			}
			reconcile()
			if e.srCount(`SELECT count(*) FROM activities a JOIN recording_group_members m ON a.id=m.activity_id
				WHERE a.id IN ($1,$2) AND m.sport_sync='matched' AND m.sport_from_rule=$3 AND a.is_electric=$3
				AND a.sub_type IS NOT DISTINCT FROM CASE WHEN $3 THEN 'mountain' END
				AND m.sport_baseline=jsonb_build_array('cycling',a.sub_type,true,false)`, id, part, !corrected) != 2 {
				t.Fatal("the two parts did not retain the same correction or eligibility for refinement")
			}
		})
	}
}

func TestSplitRefusedDuringFusion(t *testing.T) {
	e, id := newEWTEnv(t)
	e.h.ShadowFS = ewtShadowFS{e.fs}
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if ok, err := database.TryFusionLockTx(e.ctx, tx, e.userID); err != nil || !ok {
		t.Fatalf("fusion lock: %v, %v", ok, err)
	}
	rec := e.stsPostSplit(id, *ewtAt(1800), false)
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != http.StatusConflict || problem.Code != fusionCodeBusy {
		t.Fatalf("split during a fusion: %d %s", rec.Code, rec.Body)
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE user_id = $1`, e.userID); n != 1 {
		t.Errorf("%d activities after a refused split", n)
	}
	if err := tx.Rollback(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.ewtSplit(id, 1800)
}

// A split in one step waits for a running merge without losing an attempt.
func TestSplitUnderDEM_WaitsForFusion(t *testing.T) {
	e := newSTSEnv(t)
	id, recorded := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))

	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if ok, err := database.TryFusionLockTx(e.ctx, tx, e.userID); err != nil || !ok {
		t.Fatalf("fusion lock: %v, %v", ok, err)
	}
	for range 4 {
		if counts := e.vsbRun(); counts.Failed != 0 {
			t.Fatalf("job counts %+v while a merge runs", counts)
		}
		if st, ok := e.vtrState(id, valuecheck.MetricElevation); !ok || st.State != database.ValueTransitionPending || st.Split == nil {
			t.Fatalf("transition %+v (exists %t) while a merge runs, want the pending split", st, ok)
		}
		// Claimable again after the pause.
		e.exec(`UPDATE background_jobs SET lease_until = now() - interval '1 second' WHERE user_id = $1 AND job_type = $2`, e.userID, database.JobTypeValueTransition)
	}
	if err := tx.Rollback(e.ctx); err != nil {
		t.Fatal(err)
	}
	if counts := e.vsbRun(); counts.Failed != 0 {
		t.Fatalf("job counts %+v after the merge", counts)
	}
	e.stsAfterOneStep(id, acc.NewActivityID, recorded, at)
}

// A GPS edit retires an effort that ends in the last shown second, because its
// end is known only to a second. The recompute finds it again.
func TestGPSEditKeepsEffortAtTheEnd(t *testing.T) {
	e, id := newEWTEnv(t)
	e.ecSegment(300, 1200)
	e.trQueueRebuild(id)
	e.srDrain()
	end := func() int {
		return e.srCount(`SELECT COALESCE(max(extract(epoch FROM started_at - $2::timestamptz) + elapsed_time_s), 0)::int
			FROM segment_efforts WHERE activity_id = $1 AND superseded_at IS NULL`, id, rvtStart)
	}
	last := end()
	if last == 0 {
		t.Fatal("thin fixture: no effort")
	}
	e.ewtTrim(id, 0, last)
	e.srDrain()
	if got := end(); got != last {
		t.Fatalf("effort ends at %d after the trim, want %d", got, last)
	}
	edit := editor.Edit{Type: editor.EditTypeGPSOutlierSmooth, Method: "remove", Timestamps: []string{ewtAt(100).Format(time.RFC3339)}}
	if err := e.h.applySidecarEdits(e.ctx, id, e.userID, &editor.EditSidecar{Edits: []editor.Edit{edit}}); err != nil {
		t.Fatal(err)
	}
	e.srDrain()
	if got := end(); got != last {
		t.Errorf("effort ends at %d after the GPS edit, want %d", got, last)
	}
}

// A route made from a trimmed activity follows the part it shows.
func TestRouteFromTrimmedActivity(t *testing.T) {
	e, id := newEWTEnv(t)
	e.ewtTrim(id, 600, 1200)
	pts, _ := rvtTrack()
	r := chi.NewRouter()
	r.Get("/{activityId}", e.h.RouteFromActivityWaypoints)
	req := httptest.NewRequest(http.MethodGet, "/"+id, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), e.userID, false)))
	var resp struct {
		Waypoints []model.RouteWaypoint `json:"waypoints"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK || len(resp.Waypoints) < 2 {
		t.Fatalf("waypoints: %d %s", rec.Code, rec.Body)
	}
	for i, second := range map[int]int{0: 600, len(resp.Waypoints) - 1: 1200} {
		got := resp.Waypoints[i].LatLng
		if math.Abs(got[0]-pts[second].lat) > 1e-6 || math.Abs(got[1]-pts[second].lng) > 1e-6 {
			t.Errorf("waypoint %d is not the position of second %d", i, second)
		}
	}
}
