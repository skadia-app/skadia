package database

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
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

func TestRecordingGroupWithoutPrimary(t *testing.T) {
	f := newRecordingFixture(t)
	ids := []string{f.activity(1), f.activity(2)}
	// Read before the deferred primary selection runs.
	ctx := t.Context()
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	g, err := createRecordingGroupTx(ctx, tx, f.user, ids, "", "")
	if err != nil {
		t.Fatal(err)
	}
	groups, err := recordingGroupsTx(ctx, tx, f.user, &g, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].PrimaryActivityID != nil || len(groups[0].Members) != 2 || groups[0].Members[0].IsPrimary || groups[0].Members[1].IsPrimary {
		t.Fatalf("group without a primary: %+v", groups)
	}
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
	if got.Separation.Action != "blocked" || got.PrimaryActivityID != nil || len(got.Recordings) != 2 || got.Overlap != (RecordingGroupOverlap{PossiblePairs: 1}) {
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

func TestRecordingSeparationBlocked(t *testing.T) {
	for _, kind := range []string{"foreign", "cycle", "self", "outside cycle"} {
		t.Run(kind, func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b, c := f.activity(1), f.activity(2), f.activity(3)
			other := newRecordingFixture(t)
			foreign := other.activity(4)
			group := f.group(a, b, c)
			link := func(result, source string) {
				f.fuseKeepingMembers(FusionMembership{MergedID: result, SourceID: source, FieldKey: "gps"})
			}
			link(a, b)
			switch kind {
			case "foreign":
				f.exec("INSERT INTO recording_group_members(group_id,activity_id) VALUES ($1,$2)", group, foreign)
			case "cycle":
				link(b, a)
			case "self":
				link(c, c)
			case "outside cycle":
				d := f.activity(5)
				link(d, a)
				link(d, d)
			}
			detail, err := f.db.GetRecordingGroupDetails(t.Context(), f.user, group)
			if err != nil {
				t.Fatal(err)
			}
			page := f.overview(10, 0)
			assertRecordingResponseOmits(t, detail, foreign, other.user)
			assertRecordingResponseOmits(t, page, foreign, other.user)
			for _, s := range []*RecordingSeparation{detail.Separation, page.Groups[0].Separation} {
				if s == nil || s.Action != "blocked" || len(s.ReleaseIDs)+len(s.ConnectedIDs)+len(s.RevertResults) != 0 {
					t.Fatalf("unsafe action: %+v", s)
				}
			}
		})
	}
}

func TestRecordingSeparation(t *testing.T) {
	f, foreign := newRecordingFixture(t), newRecordingFixture(t)
	source, inner, second, spare, external := f.activity(1), f.activity(2), f.activity(3), f.activity(4), f.activity(5)
	g := f.group(inner, source, second, spare)
	other := foreign.activity(6)
	f.exec("UPDATE recording_group_members SET is_fused=true WHERE activity_id=$1", spare)
	f.exec("UPDATE activities SET source='fusion' WHERE id=$1", spare)
	f.exec("UPDATE activities SET title='Outer', title_is_manual=true,distance_m=3200 WHERE id=$1", external)
	f.fuseKeepingMembers(FusionMembership{MergedID: other, SourceID: inner, FieldKey: "gps"}, FusionMembership{MergedID: spare, SourceID: other, FieldKey: "hr"})
	foreign.fuseKeepingMembers(FusionMembership{MergedID: inner, SourceID: spare, FieldKey: "gps"})
	check := func(action string, released, results []string) {
		t.Helper()
		detail, err := f.db.GetRecordingGroupDetails(t.Context(), f.user, g)
		if err != nil {
			t.Fatal(err)
		}
		list, err := f.db.GetRecordingGroupsForUser(t.Context(), f.user, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		page := f.overview(10, 0).Groups[0]
		assertRecordingResponseOmits(t, detail, other, foreign.user)
		assertRecordingResponseOmits(t, page, other, foreign.user)
		if !reflect.DeepEqual(detail.Separation, page.Separation) || !reflect.DeepEqual(detail.Separation, list[0].Separation) {
			t.Fatal("different group actions")
		}
		s := detail.Separation
		slices.Sort(released)
		var got []string
		for _, result := range s.RevertResults {
			got = append(got, result.ID)
			if result.ID == external && (result.DisplayTitle == nil || *result.DisplayTitle != "Outer" || result.DistanceM == nil || *result.DistanceM != 3200) {
				t.Errorf("outer result: %+v", result)
			}
		}
		if s.Action != action || !slices.Equal(s.ReleaseIDs, released) || !slices.Equal(got, results) || len(s.ConnectedIDs) != len(detail.Members)-len(released) {
			t.Fatalf("separation=%+v, want %s %v %v", s, action, released, results)
		}
	}
	// A split part with an inherited flag and sources without their result are free.
	f.fuseKeepingMembers(FusionMembership{MergedID: external, SourceID: source, FieldKey: "hr"}, FusionMembership{MergedID: external, SourceID: spare, FieldKey: "gps"})
	check("dissolve", []string{source, inner, second, spare}, nil)
	f.fuseKeepingMembers(FusionMembership{MergedID: inner, SourceID: source, FieldKey: "gps"}, FusionMembership{MergedID: inner, SourceID: source, FieldKey: "hr"})
	check("release", []string{second, spare}, []string{inner})
	f.fuseKeepingMembers(FusionMembership{MergedID: second, SourceID: source, FieldKey: "gps"})
	check("release", []string{spare}, []string{inner, second})
	f.fuseKeepingMembers(FusionMembership{MergedID: second, SourceID: inner, FieldKey: "hr"})
	check("release", []string{spare}, []string{second})
	f.fuseKeepingMembers(FusionMembership{MergedID: external, SourceID: second, FieldKey: "gps"})
	check("release", []string{spare}, []string{external})
	f.fuseKeepingMembers(FusionMembership{MergedID: second, SourceID: spare, FieldKey: "hr"})
	check("revert", nil, []string{external})
}

func TestRecordingSeparationPrimary(t *testing.T) {
	for _, action := range []string{"dissolve", "release", "revert"} {
		for _, choice := range []string{PrimaryChoiceUser, PrimaryChoiceAuto} {
			for i, role := range []string{"result", "source", "other"} {
				if action == "revert" && role == "other" {
					continue
				}
				t.Run(action+"/"+choice+"/"+role, func(t *testing.T) {
					f := newRecordingFixture(t)
					result, source, other := f.activity(1), f.activity(2), f.activity(3)
					ids := []string{result, source, other}
					if action == "revert" {
						ids = ids[:2]
					}
					g := f.group(ids[0], ids[1:]...)
					if action == "dissolve" {
						f.fuseKeepingMembers(FusionMembership{MergedID: result, SourceID: f.activity(4), FieldKey: "gps"}, FusionMembership{MergedID: f.activity(5), SourceID: source, FieldKey: "gps"})
					} else {
						f.fuseKeepingMembers(FusionMembership{MergedID: result, SourceID: source, FieldKey: "gps"})
					}
					// Automatic groups may have an older primary if the links changed
					// since membership last changed. Force each possible starting role.
					f.exec("UPDATE recording_groups SET primary_activity_id=$2, primary_choice=$3 WHERE id=$1", g, ids[i], choice)
					assertGroupFlags(t, f.db, ids[i], ids...)
					if got := f.overview(1, 0).Groups[0].Separation.Action; got != action {
						t.Fatalf("action = %s", got)
					}
					err := f.db.DissolveRecordingGroup(t.Context(), f.user, g)
					if action == "dissolve" {
						if err != nil {
							t.Fatal(err)
						}
						for _, id := range ids {
							if activitySecondaryFlag(t, f.db, id) {
								t.Fatal("secondary after dissolution")
							}
						}
						f.checkSport("SELECT NOT EXISTS(SELECT FROM recording_groups WHERE id=$1)", g)
						return
					}
					if !errors.Is(err, ErrRecordingGroupConnected) {
						t.Fatalf("dissolve: %v", err)
					}
					assertGroupFlags(t, f.db, ids[i], ids...)
					if action == "revert" {
						return
					}
					got, err := f.db.ReleaseRecordings(t.Context(), f.user, g, ids, []string{other})
					if err != nil {
						t.Fatal(err)
					}
					want, origin := ids[i], choice
					if choice == PrimaryChoiceAuto || want == other {
						want, origin = pickPrimary(t, f.db, ids[:2]), PrimaryChoiceAuto
					}
					if got.PrimaryActivityID == nil || *got.PrimaryActivityID != want || got.PrimaryChoice != origin || len(got.Members) != 2 || got.Separation.Action != "revert" || activitySecondaryFlag(t, f.db, other) {
						t.Fatalf("after release: %+v", got)
					}
					assertGroupFlags(t, f.db, want, result, source)
				})
			}
		}
	}
}

func TestReleaseRecordingsCountingSportsAndPairs(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c := f.recording("cycling", "", 1), f.recording("cycling", "mountain", 0), f.recording("cycling", "road", 0)
	extra, external := f.activity(1), f.activity(2)
	normal, partial := f.recording("cycling", "", 0), f.recording("cycling", "", 0)
	g := f.group(c, a, b, extra, normal, partial)
	f.fuseKeepingMembers(FusionMembership{MergedID: a, SourceID: b, FieldKey: "gps"}, FusionMembership{MergedID: external, SourceID: extra, FieldKey: "gps"})
	f.pair(a, b, 95)
	f.pair(c, b, 90)
	f.pair(c, extra, 97)
	f.pair(extra, external, 98)
	f.exec(`UPDATE activities SET exclude_from_totals=true,exclude_from_load=true,exclude_from_records=true,
		exclude_from_segments=true,exclude_from_places=true,exclude_from_heatmap=true,exclude_from_gear=true WHERE id=$1`, c)
	f.exec("UPDATE activities SET exclude_from_load=true,exclude_from_heatmap=true WHERE id=$1", partial)
	f.exec("UPDATE activities SET exclude_from_records=true WHERE id=$1", a)
	f.exec("DELETE FROM activity_derived_recompute_queue WHERE user_id=$1", f.user)
	if len(f.syncSports(g).compare().Choices) == 0 {
		t.Fatal("missing initial sport question")
	}
	check := func(released bool) {
		t.Helper()
		for i, area := range countingAreaColumns {
			rows, err := f.db.Pool.Query(t.Context(), "SELECT a.id::text FROM activities a WHERE a.user_id=$1 AND "+CountedActivitySQL(CountingArea(i))+" ORDER BY a.id", f.user)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			want := []string{external}
			if released {
				want = append(want, normal)
				if CountingArea(i) != CountingRecords {
					want = append(want, a)
				}
				if CountingArea(i) != CountingLoad && CountingArea(i) != CountingHeatmap {
					want = append(want, partial)
				}
			}
			slices.Sort(want)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%s after release=%t: %v, %v want %v", area, released, got, err, want)
			}
		}
	}
	check(false)
	group, err := f.db.ReleaseRecordings(t.Context(), f.user, g, []string{a, b, c, extra, normal, partial}, []string{c, extra, normal, partial})
	if err != nil {
		t.Fatal(err)
	}
	if group.SportQuestion != nil || *group.PrimaryActivityID != a {
		t.Fatalf("unexpected group: %+v", group)
	}
	check(true)
	f.checkSport("SELECT count(*)=6 FROM activity_derived_recompute_queue WHERE user_id=$1", f.user)
	f.checkSport(`SELECT count(*)=4 AND bool_and((dismissed_at IS NOT NULL)=
		(activity_id_a=ANY($2::uuid[]) OR activity_id_b=ANY($2::uuid[]))) FROM fusion_candidates WHERE user_id=$1`, f.user, []string{c, extra})
	f.syncSports(g)
	f.checkSport("SELECT sub_type='mountain' FROM activities WHERE id=$1", a)
	f.checkSport("SELECT sub_type='road' AND NOT is_group_secondary FROM activities WHERE id=$1", c)
	f.checkSport("SELECT NOT is_group_secondary FROM activities WHERE id=$1", extra)
}
