package database

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

func (f recordingFixture) cases(limit int) FusionCasePage {
	f.t.Helper()
	page, err := f.db.GetFusionCases(f.t.Context(), f.user, limit)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, c := range page.Cases {
		if c.Blockers == nil || c.Blocked != (len(c.Blockers) > 0) {
			f.t.Fatalf("inconsistent blockers: %+v", c)
		}
	}
	return page
}

func TestFusionCasesJoin(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c, single := f.activity(4), f.activity(3), f.activity(1), f.activity(2)
	group := f.group(a, b, c)
	f.pair(a, single, 92)
	f.pair(single, b, 97)
	f.pair(c, single, 94)
	f.exec(`INSERT INTO activity_tracks (activity_id, track_simplified) VALUES
		($1, ST_GeomFromText('LINESTRING(1 1,2 2)',4326))`, single)
	page := f.cases(20)
	if page.Total != 1 || len(page.Cases) != 1 {
		t.Fatalf("join page = %+v", page)
	}
	got := page.Cases[0]
	left, right := got.Sides[0], got.Sides[1]
	if got.Kind != "join" || got.Key != "join:"+single+":"+group || got.Blocked || got.PossiblePairs != 3 ||
		len(got.Pairs) != 3 || left.GroupID != nil || len(left.Recordings) != 1 || left.Recordings[0].ID != single ||
		right.GroupID == nil || *right.GroupID != group || len(right.Recordings) != 3 ||
		right.Recordings[0].ID != a || right.Recordings[1].ID != c || right.Recordings[2].ID != b {
		t.Fatalf("join = %+v", got)
	}
	if track := left.Recordings[0].TrackGeoJSON; track == nil || !strings.Contains(*track, `"type":"LineString"`) {
		t.Errorf("missing single track")
	}
	if ok, err := f.db.JoinRecordingGroup(t.Context(), f.user, group, single); err != nil || !ok {
		t.Fatalf("join = %t, %v", ok, err)
	}
	if after := f.cases(100); after.Total != 0 || len(after.Cases) != 0 || after.Cases == nil {
		t.Fatalf("grouped pair still shown: %+v", after)
	}
}

func TestFusionCasesReportFusionSources(t *testing.T) {
	f := newRecordingFixture(t)
	source, other, single := f.activity(1), f.activity(2), f.activity(3)
	f.group(source, other)
	result := f.activity(4)
	insertPrimaryRuleFusion(t, f.db, f.user, result, single)
	f.fuseKeepingMembers(FusionMembership{MergedID: result, SourceID: source, FieldKey: "gps"})
	f.pair(single, other, 95)
	got := map[string]int{}
	for _, side := range f.cases(1).Cases[0].Sides {
		for _, r := range side.Recordings {
			got[r.ID] = r.FusionSourceCount
		}
	}
	if want := map[string]int{source: 1, other: 0, single: 1}; !maps.Equal(got, want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
}

func TestFusionCasesMergeAndDismiss(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, c, d, source := f.activity(1), f.activity(2), f.activity(3), f.activity(4), f.activity(5)
	insertPrimaryRuleFusion(t, f.db, f.user, a, source)
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, a, source)
	g, h := f.group(a, b, source), f.group(c, d)
	f.pair(a, b, 100)
	f.pair(a, c, 99)
	f.pair(d, a, 96)
	f.pair(b, c, 97)
	f.pair(d, b, 95)
	page := f.cases(20)
	if page.Total != 1 || len(page.Cases) != 1 {
		t.Fatalf("merge page = %+v", page)
	}
	got := page.Cases[0]
	if got.Kind != "merge" || got.Key != "merge:"+min(g, h)+":"+max(g, h) || got.Blocked || got.PossiblePairs != 6 ||
		len(got.Pairs) != 4 || !slices.Contains(got.Pairs, FusionCasePair{d, a, 96}) {
		t.Fatalf("merge = %+v", got)
	}
	for i, pair := range got.Pairs {
		if err := DismissFusionCandidates(t.Context(), f.db.Pool, f.user, []string{pair.ActivityIDA, pair.ActivityIDB}); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			partial := f.cases(1)
			if partial.Total != 1 || len(partial.Cases) != 1 || partial.Cases[0].Key != got.Key ||
				!slices.Equal(partial.Cases[0].Pairs, got.Pairs[3:]) {
				t.Fatalf("partial dismissal = %+v", partial)
			}
		}
	}
	if empty := f.cases(0); empty.Total != 0 || empty.Cases == nil || len(empty.Cases) != 0 {
		t.Fatalf("count after dismissal = %+v", empty)
	}
	f.exec(`UPDATE fusion_candidates SET dismissed_at = NULL WHERE user_id = $1`, f.user)
	if restored := f.cases(20); len(restored.Cases) != 1 || !slices.Equal(restored.Cases[0].Pairs, got.Pairs) {
		t.Fatalf("restored = %+v", restored)
	}
	groups := f.overview(50, 0)
	if groups.Groups[0].Overlap.ComparedPairs+groups.Groups[1].Overlap.ComparedPairs != 1 {
		t.Fatal("lost the comparison within the group")
	}
	// Reproduce a legacy leg in the group. It has no pair of its own.
	f.exec(`DELETE FROM activity_fusion_memberships WHERE source_id = $1`, source)
	if legacy := f.cases(1); len(legacy.Cases) != 1 || !legacy.Cases[0].Blocked {
		t.Fatalf("merge with a leg = %+v", legacy)
	}
}

func TestFusionCasesMultipleBlockedMembers(t *testing.T) {
	f := newRecordingFixture(t)
	a, b, legA, legB := f.activity(1), f.activity(2), f.activity(3), f.activity(4)
	// Legacy legs in both groups, neither with a comparison of its own.
	for parent, leg := range map[string]string{a: legA, b: legB} {
		insertPrimaryRuleFusion(t, f.db, f.user, parent, leg)
		f.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, leg)
		f.group(parent, leg)
		f.exec(`DELETE FROM activity_fusion_memberships WHERE source_id = $1`, leg)
	}
	f.pair(a, b, 95)
	got := f.cases(1).Cases[0]
	want := map[string]string{legA: a, legB: b}
	for _, blocker := range got.Blockers {
		if blocker.Reason != "multisport_leg" || blocker.Activity == nil || blocker.Activity.ID != want[blocker.RecordingID] {
			t.Fatalf("unexpected leg: %+v", blocker)
		}
		delete(want, blocker.RecordingID)
	}
	if len(want) != 0 {
		t.Fatalf("missing blockers: %v", want)
	}
}

func TestFusionCasesSourceWithParentAndSeveralFields(t *testing.T) {
	f := newRecordingFixture(t)
	source, result := f.activity(1), f.activity(2)
	insertPrimaryRuleFusion(t, f.db, f.user, result, source)
	f.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'power', $3)`, result, source, f.user)
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, result, source)
	f.exec(`UPDATE activities SET title = 'Lake circuit', title_is_manual = true WHERE id = $1`, result)
	f.pair(source, f.activity(3), 98)
	got := f.cases(1).Cases[0].Blockers
	if len(got) != 1 || got[0].RecordingID != source || got[0].Reason != "fusion_source" || got[0].Activity == nil ||
		got[0].Activity.ID != result || got[0].Activity.DisplayTitle != "Lake circuit" || !got[0].Activity.TitleIsManual {
		t.Fatalf("unexpected fusion: %+v", got)
	}
}

func TestFusionCasesAccount(t *testing.T) {
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	single, a, b, wrongGroup := f.activity(0), f.activity(1), f.activity(2), f.activity(3)
	foreign, member := other.activity(4), other.activity(5)
	foreignGroup := other.group(other.activity(6), wrongGroup)
	group := f.group(a, b, member)
	f.pair(single, b, 92)
	f.pair(foreign, a, 99)
	f.pair(single, foreign, 98)
	f.pair(single, member, 97)
	f.pair(wrongGroup, a, 96)
	other.pair(single, a, 95)
	other.pair(foreign, member, 94)
	page := f.cases(100)
	assertRecordingResponseOmits(t, page, foreign, member, wrongGroup, foreignGroup, other.user)
	if page.Total != 1 || len(page.Cases) != 1 || f.cases(0).Total != 1 {
		t.Fatalf("unexpected case count: %+v", page)
	}
	got := page.Cases[0]
	if got.Key != "join:"+single+":"+group || got.PossiblePairs != 2 || !slices.Equal(got.Pairs, []FusionCasePair{{single, b, 92}}) {
		t.Fatalf("unexpected case %+v", got)
	}
}

func TestFusionCasesBlockedMatchesGroupAdmission(t *testing.T) {
	f, other := newRecordingFixture(t), newRecordingFixture(t)
	source, peer, result := f.activity(1), f.activity(2), other.activity(3)
	insertPrimaryRuleFusion(t, f.db, other.user, result, source)
	f.exec(`UPDATE activities SET title = 'Private circuit' WHERE id = $1`, result)
	f.pair(source, peer, 90)
	page := f.cases(1)
	if len(page.Cases) != 1 || !page.Cases[0].Blocked {
		t.Fatalf("expected a blocked pair: %+v", page)
	}
	if _, err := f.db.GroupRecordings(t.Context(), f.user, []string{source, peer}); !errors.Is(err, ErrFusionSource) {
		t.Fatalf("admission returned %v, want ErrFusionSource", err)
	}
	f.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, result, peer)
	page = f.cases(1)
	if got := page.Cases[0].Blockers; len(got) != 2 || got[0].Activity != nil || got[1].Activity != nil {
		t.Fatalf("foreign targets must stay hidden: %+v", got)
	}
	assertRecordingResponseOmits(t, page, result, other.user, "Private circuit")
}

func TestFusionCasesLimitOrderAndBlocks(t *testing.T) {
	f := newRecordingFixture(t)
	leg, source, whole, other := f.activity(1), f.activity(2), f.activity(9), f.activity(4)
	f.exec(`UPDATE activities SET parent_id=$1 WHERE id=$2`, whole, leg)
	insertPrimaryRuleFusion(t, f.db, f.user, whole, source)
	f.pair(leg, other, 100)
	f.pair(other, source, 99)
	// The later group member has no open pair and cannot affect the tie.
	a, b := f.activity(7), f.activity(11)
	f.group(a, b)
	f.pair(source, a, 98)
	f.pair(a, other, 90)
	f.pair(whole, other, 90)
	f.pair(whole, f.activity(0), 91)
	page := f.cases(20)
	if page.Total != 6 || len(page.Cases) != 6 {
		t.Fatalf("cases = %+v", page)
	}
	for i, c := range page.Cases {
		if c.Blocked != (i >= 3) || c.Pairs[0].OverlapPercent != []float64{91, 90, 90, 100, 99, 98}[i] {
			t.Errorf("case %d = %+v", i, c)
		}
	}
	for i, id := range []string{leg, source, source} {
		got := page.Cases[i+3].Blockers
		if len(got) != 1 || got[0].RecordingID != id || got[0].Activity == nil || got[0].Activity.ID != whole ||
			got[0].Reason != []string{"multisport_leg", "fusion_source", "fusion_source"}[i] {
			t.Fatalf("case %d blockers = %+v", i+3, got)
		}
	}
	if page.Cases[2].Kind != "join" || page.Cases[1].Key != "pair:"+min(whole, other)+":"+max(whole, other) {
		t.Fatalf("wrong tie break: %+v", page)
	}
	f.exec(`WITH added AS (
		INSERT INTO activities (user_id,sport_type,started_at)
		SELECT $1::uuid, 'cycling', '2032-01-01'::timestamptz FROM generate_series(1,100) RETURNING id
	) INSERT INTO fusion_candidates (user_id,activity_id_a,activity_id_b,overlap_percent)
	  SELECT $1::uuid::text,$2,id,88 FROM added`, f.user, other)
	count, limited := f.cases(0), f.cases(100)
	if count.Cases == nil || len(count.Cases) != 0 || count.Total != 106 || limited.Total != count.Total || len(limited.Cases) != 100 {
		t.Fatalf("totals = %d / %d, rows = %d", count.Total, limited.Total, len(limited.Cases))
	}
	if !slices.IsSortedFunc(limited.Cases[3:], func(a, b FusionCase) int { return strings.Compare(a.Key, b.Key) }) {
		t.Error("ties not sorted by key")
	}
}

// A membership committed between the page and the previews must first
// appear on the next request, even if it resolves the entire case.
func TestFusionCasesAndGroupOverviewReadOneSnapshot(t *testing.T) {
	for _, name := range []string{"cases", "overview"} {
		t.Run(name, func(t *testing.T) {
			f := newRecordingFixture(t)
			a, b, c := f.activity(1), f.activity(2), f.activity(3)
			group := f.group(a, b)
			f.pair(a, c, 98)
			trace := &analyticsReadTrace{onQueryOnce: recordingPreviewsSQL, onQueryFn: func() {
				if ok, err := f.db.JoinRecordingGroup(t.Context(), f.user, group, c); err != nil || !ok {
					t.Fatalf("concurrent join = %t, %v", ok, err)
				}
			}}
			reader := recordingFixture{t, targetCollectionTraceDB(t, trace), f.user}
			if name == "cases" {
				page := reader.cases(20)
				if page.Total != 1 || len(page.Cases) != 1 || page.Cases[0].PossiblePairs != 2 || f.cases(0).Total != 0 {
					t.Fatalf("inconsistent case: %+v", page)
				}
			} else {
				page := reader.overview(50, 0)
				if len(page.Groups) != 1 || len(page.Groups[0].Recordings) != 2 || len(f.overview(50, 0).Groups[0].Recordings) != 3 {
					t.Fatalf("inconsistent group: %+v", page)
				}
			}
			trace.assertSingleRRO(t, name)
		})
	}
}
