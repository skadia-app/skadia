package database

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type recordingFixture struct {
	t    *testing.T
	db   *DB
	user string
}

func newRecordingFixture(t *testing.T) recordingFixture {
	t.Helper()
	db := primaryChoiceTestDB(t)
	return recordingFixture{t, db, seedFusionTestUser(t, db.Pool)}
}

func (f recordingFixture) activity(hour int) string {
	f.t.Helper()
	at := time.Date(2032, 1, 1, hour, 0, 0, 0, time.UTC)
	return seedFusionTestActivity(f.t, f.db.Pool, f.user, at, nil, true)
}

func (f recordingFixture) group(primary string, others ...string) string {
	f.t.Helper()
	g, err := f.db.CreateRecordingGroup(f.t.Context(), f.user, append([]string{primary}, others...), primary, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return g.ID
}

func (f recordingFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f recordingFixture) pair(a, b string, percent float64) {
	f.t.Helper()
	f.exec(`INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent)
		VALUES ($1, $2, $3, $4)`, f.user, a, b, percent)
}

func (f recordingFixture) overview(limit, offset int) RecordingGroupPage {
	f.t.Helper()
	page, err := f.db.GetRecordingGroupOverview(f.t.Context(), f.user, limit, offset)
	if err != nil {
		f.t.Fatal(err)
	}
	return page
}

func TestRecordingGroupOverviewPagesAndComparisons(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.activity(5), f.activity(1), f.activity(3)
	insertPrimaryRuleFusion(t, f.db, f.user, a, f.activity(2))
	newer := f.group(a, b, c) // The result was grouped without the membership flag.
	older := f.group(f.activity(4), f.activity(9))
	f.pair(a, b, 95.25)
	f.pair(c, b, 90)
	f.pair(c, a, 100)
	if err := DismissFusionCandidates(t.Context(), f.db.Pool, f.user, []string{c, a}); err != nil {
		t.Fatal(err)
	}
	first := f.overview(1, 0)
	if first.Total != 2 || len(first.Groups) != 1 || first.Groups[0].ID != newer {
		t.Fatalf("first page = %+v", first)
	}
	g := first.Groups[0]
	r := g.Recordings
	if len(r) != 3 || r[0].ID != a || !r[0].IsPrimary || !r[0].IsFused || r[1].ID != b || r[2].ID != c {
		t.Fatalf("recordings = %+v", r)
	}
	o := g.Overlap
	if o.PossiblePairs != 3 || o.ComparedPairs != 2 || o.MinPercent == nil || *o.MinPercent != 90 || o.MaxPercent == nil || *o.MaxPercent != 95.25 {
		t.Fatalf("overlap = %+v", o)
	}
	second := f.overview(1, 1)
	if second.Total != 2 || len(second.Groups) != 1 || second.Groups[0].ID != older ||
		second.Groups[0].Overlap != (RecordingGroupOverlap{PossiblePairs: 1}) {
		t.Fatalf("second page = %+v", second)
	}
	if empty := f.overview(1, 2); empty.Total != 2 || empty.Groups == nil || len(empty.Groups) != 0 {
		t.Fatalf("empty page = %+v", empty)
	}
}

func TestRecordingGroupOverviewAccountAndTracks(t *testing.T) {
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	whole, first, last := f.activity(1), f.activity(2), f.activity(3)
	foreignLeg, foreignMember := other.activity(4), other.activity(9)
	other.group(other.activity(5), other.activity(6))
	f.exec(`UPDATE activities SET sport_type = 'multisport', timezone = 'Etc/UTC' WHERE id = $1`, whole)
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id IN ($2,$3,$4)`, whole, last, first, foreignLeg)
	f.exec(`INSERT INTO activity_tracks (activity_id, track_simplified) VALUES
		($1, ST_GeomFromText('LINESTRING(4 4,5 5)',4326)),
		($2, ST_GeomFromText('LINESTRING(1 1,2 2)',4326)),
		($3, ST_GeomFromText('LINESTRING(7 7,8 8)',4326))`, last, first, foreignLeg)
	ownDevice, foreignDevice := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO devices (id,user_id,type,custom_name) VALUES
		($1,$2,'recorder','Own'), ($3,$4,'recorder','Other')`, ownDevice, f.user, foreignDevice, other.user)
	peer := f.activity(0)
	f.exec(`UPDATE activities SET recording_device_id = $1 WHERE id = $2`, ownDevice, whole)
	f.exec(`UPDATE activities SET recording_device_id = $1, has_gps = false WHERE id = $2`, foreignDevice, peer)
	// Invalid membership and primary. The group date must fall back to the
	// latest owned recording and the response must never name the other one.
	g := f.group(foreignMember, whole, peer)
	later := f.group(f.activity(6), f.activity(7))
	f.pair(whole, foreignMember, 97)
	other.pair(whole, peer, 96)
	page := f.overview(50, 0)
	if page.Total != 2 || len(page.Groups) != 2 || page.Groups[0].ID != later || page.Groups[1].ID != g {
		t.Fatalf("group order or count = %+v", page)
	}
	got := page.Groups[1]
	if got.PrimaryActivityID != nil || len(got.Recordings) != 2 || got.Overlap != (RecordingGroupOverlap{PossiblePairs: 1}) {
		t.Fatalf("invalid member affected the group: %+v", got)
	}
	noGPS, parent := got.Recordings[0], got.Recordings[1]
	if noGPS.ID != peer || noGPS.RecordingDeviceName != nil || noGPS.TrackGeoJSON != nil || noGPS.ElevationGainM != nil {
		t.Fatalf("wrong metadata: %+v", noGPS)
	}
	if parent.ID != whole || parent.Timezone == nil || *parent.Timezone != "Etc/UTC" ||
		parent.RecordingDeviceName == nil || *parent.RecordingDeviceName != "Own" || parent.TrackGeoJSON == nil {
		t.Fatalf("wrong multisport metadata: %+v", parent)
	}
	var track struct {
		Type        string
		Coordinates [][][]float64
	}
	if err := json.Unmarshal([]byte(*parent.TrackGeoJSON), &track); err != nil || track.Type != "MultiLineString" ||
		len(track.Coordinates) != 2 || track.Coordinates[0][0][0] != 1 || track.Coordinates[1][0][0] != 4 {
		t.Fatalf("unexpected multisport track %s, %v", *parent.TrackGeoJSON, err)
	}
	assertRecordingResponseOmits(t, page, foreignMember, foreignLeg, other.user, "Other")
}

// fuseKeepingMembers records fusions whose sources stay members of their group,
// as after a merge within it.
func (f recordingFixture) fuseKeepingMembers(memberships ...FusionMembership) {
	f.t.Helper()
	for i := range memberships {
		memberships[i].UserID = f.user
	}
	if err := pgx.BeginFunc(f.t.Context(), f.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.t.Context(), `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
			return err
		}
		return InsertFusionMemberships(f.t.Context(), tx, memberships)
	}); err != nil {
		f.t.Fatal(err)
	}
}

// The pages offer fusing from this count, so the overview and the group itself
// must report the same: each recording counts the results it went into, and a
// nested result is itself a source.
func TestRecordingGroupOverviewFusionSourceCount(t *testing.T) {
	f := newRecordingFixture(t)
	result, source, other := f.activity(1), f.activity(2), f.activity(3)
	g := f.group(result, source, other)
	second, outer := f.activity(4), f.activity(5)
	f.fuseKeepingMembers(
		FusionMembership{MergedID: result, SourceID: source, FieldKey: "gps"},
		FusionMembership{MergedID: result, SourceID: source, FieldKey: "hr"},
		FusionMembership{MergedID: second, SourceID: source, FieldKey: "gps"},
		FusionMembership{MergedID: outer, SourceID: result, FieldKey: "gps"},
	)
	want := map[string]int{result: 1, source: 2, other: 0}
	overview := map[string]int{}
	for _, r := range f.overview(1, 0).Groups[0].Recordings {
		overview[r.ID] = r.FusionSourceCount
	}
	members, err := f.db.GetRecordingGroupMembers(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	detail := map[string]int{}
	for _, m := range members {
		detail[m.ActivityID] = m.FusionSourceCount
	}
	if !maps.Equal(overview, want) || !maps.Equal(detail, want) {
		t.Fatalf("counts = %v (overview), %v (members), want %v", overview, detail, want)
	}
}

func TestCountFusionMembershipsAsSourceStaysInAccount(t *testing.T) {
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	source, result := f.activity(1), f.activity(2)
	// A row of another account must not count.
	other.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`,
		other.activity(3), source, other.user)
	for _, want := range []int{0, 1} {
		if n, err := f.db.CountFusionMembershipsAsSource(t.Context(), source); err != nil || n != want {
			t.Fatalf("count = %d, %v, want %d", n, err, want)
		}
		if want == 0 {
			f.fuseKeepingMembers(FusionMembership{MergedID: result, SourceID: source, FieldKey: "gps"})
		}
	}
}

func assertRecordingResponseOmits(t *testing.T, data any, forbidden ...string) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range forbidden {
		if strings.Contains(string(raw), s) {
			t.Errorf("unexpected value %q in response", s)
		}
	}
}

func TestRecordingGroupOverviewShortTrack(t *testing.T) {
	f := newRecordingFixture(t)
	a := f.activity(1)
	f.group(a, f.activity(0))
	// The bend is smaller than the stored simplification tolerance but
	// covers a visible fraction of this short recording.
	f.exec(`WITH line AS (
		SELECT ST_GeomFromText('LINESTRING(0 0,0.0005 0.000043,0.001 0)',4326) AS geom
	) INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox)
	  SELECT $1, geom, ST_Simplify(geom,0.0001), ST_Envelope(geom) FROM line`, a)
	track := f.overview(1, 0).Groups[0].Recordings[0].TrackGeoJSON
	if track == nil {
		t.Fatal("missing short track")
	}
	var line struct{ Coordinates [][2]float64 }
	if err := json.Unmarshal([]byte(*track), &line); err != nil || len(line.Coordinates) != 3 || line.Coordinates[1][1] != 0.000043 {
		t.Fatalf("short track lost detail: %s, %v", *track, err)
	}
}
