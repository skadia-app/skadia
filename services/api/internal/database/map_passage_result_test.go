package database

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func resultSource(id string, samples ...passageSample) mapPassageSource {
	return mapPassageSource{
		OutingID: id, DeviceID: id, ActivityID: id, DeviceStart: checkpointSecond(0),
		Title: new("Example ride"), SportType: "cycling", IsElectric: true, Timezone: new("UTC"),
		Recording: passageTrack(nil, samples...), AllowEdge: allowMapPassageEdge,
	}
}

func passageResults(t *testing.T, req model.MapSearch, sources ...mapPassageSource) *mapPassageResult {
	t.Helper()
	s := &mapPassageResult{userID: "owner", req: req, course: testMapPassageCourse(t, mapPassageControls(0, 120))}
	for _, src := range sources {
		if err := s.visit(t.Context(), src); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func resultPage(t *testing.T, s *mapPassageResult) *model.MapPassagePage {
	t.Helper()
	result, err := s.response(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result.(*model.MapPassagePage)
}

func TestMapPassageResultPages(t *testing.T) {
	req := model.MapSearch{Direction: "forward", Sort: "date", Order: "desc", Limit: 1}
	src := resultSource("a", passageSample{0, 0, 0}, passageSample{24, 120, 0}, passageSample{48, 0, 0}, passageSample{84, 120, 12})
	other := src
	other.ActivityID, other.DeviceID = "other", "other"
	later := resultSource("b", passageSample{100, 0, 0}, passageSample{148, 120, 0})
	s := passageResults(t, req, other, src, later)
	first := resultPage(t, s)
	if first.Counts != (model.MapPassageCounts{Forward: 3, Reverse: 1}) || first.Total != 3 || len(first.Items) != 1 || first.Items[0].OutingID != "b" || first.NextOffset == nil || *first.NextOffset != 1 {
		t.Fatalf("first: %+v", first)
	}
	req.Offset, req.Revision = 1, first.Revision
	second := resultPage(t, passageResults(t, req, src, other, later))
	repeat := second.Items[0]
	if second.Counts != first.Counts || repeat.Occurrence != 2 || repeat.DurationS != 18 || !repeat.StartedAt.Equal(checkpointSecond(57)) || !repeat.EndedAt.Equal(checkpointSecond(75)) ||
		repeat.Direction != "forward" || !repeat.IsElectric || repeat.SportType != "cycling" || repeat.ElevationGainM == nil || math.Abs(*repeat.ElevationGainM-6) > 1e-6 {
		t.Fatalf("second: %+v", second)
	}
	req.Offset, req.Revision, req.AnchorID = 0, "", repeat.ID
	req.Sort, req.Order, req.Filters = "duration", "desc", map[string]string{"sport_type": "cycling"}
	anchor := resultPage(t, passageResults(t, req, src, later))
	if anchor.Counts != first.Counts || anchor.Offset != 1 || anchor.Items[0].ID != repeat.ID || anchor.Revision == first.Revision {
		t.Fatalf("anchor after sorting: %+v", anchor)
	}
	src.Recording = passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 0})
	missing := resultPage(t, passageResults(t, req, src, later))
	if missing.Offset != 0 || missing.Items[0].OutingID != "b" {
		t.Fatalf("missing repeat: %+v", missing)
	}
	req.AnchorID, req.Direction = "", "reverse"
	back := resultPage(t, passageResults(t, req, src, other, later))
	if back.Counts != (model.MapPassageCounts{Forward: 2, Reverse: 1}) || back.Total != 1 || back.Items[0].Direction != "reverse" || back.Items[0].Occurrence != 1 || back.Items[0].OutingID != "a" {
		t.Fatalf("secondary return: %+v", back)
	}
	req.Offset, req.Revision = math.MaxInt, back.Revision
	beyond := resultPage(t, passageResults(t, req, src, other, later))
	if beyond.Counts != back.Counts || beyond.NextOffset != nil || beyond.Items == nil || len(beyond.Items) != 0 {
		t.Fatalf("overflowing offset: %+v", beyond)
	}
}

func TestMapPassageCountsUseEligibleDevicePerDirection(t *testing.T) {
	primary := resultSource("main", passageSample{0, 120, 0}, passageSample{24, 0, 0})
	other := resultSource("main", passageSample{0, 0, 0}, passageSample{24, 120, 0}, passageSample{48, 0, 0}, passageSample{72, 120, 0})
	other.ActivityID, other.DeviceID = "other", "other"
	req := model.MapSearch{Direction: "reverse", Limit: 1}
	page := resultPage(t, passageResults(t, req, primary, other))
	if page.Total != 1 || page.Counts != (model.MapPassageCounts{Forward: 2, Reverse: 1}) {
		t.Fatalf("secondary forward passages: %+v", page)
	}
	// Only the opposite direction changes. The retained row is identical.
	req.Revision = page.Revision
	if _, err := passageResults(t, req, primary).response(t.Context()); !errors.Is(err, ErrMapSearchChanged) {
		t.Fatalf("obsolete counts accepted: %v", err)
	}
}

func TestMapPassageCountsAcrossSportChange(t *testing.T) {
	f := newPassageSourceFixture(t)
	whole := f.track("multisport", "LINESTRING(12 42,12.002 42,12 42,12.001 42,12.002 42)", nil, checkpointSecond(0))
	f.track("running", "LINESTRING(12 42,12.002 42,12 42,12.001 42)", whole, checkpointSecond(0))
	f.track("cycling", "LINESTRING(12.001 42,12.002 42)", whole, checkpointSecond(30))
	course := testMapPassageCourse(t, []mapPassageControl{{[2]float64{12, 42}, 20}, {[2]float64{12.002, 42}, 20}})
	check := func(filters map[string]string, want int) {
		t.Helper()
		ctx := t.Context()
		s := &mapPassageResult{userID: f.user, course: course, req: model.MapSearch{Direction: "forward", Filters: filters, Limit: 1}}
		if err := f.visit(ctx, filters, func(src mapPassageSource) error { return s.visit(ctx, src) }); err != nil {
			t.Fatal(err)
		}
		if err := s.flush(ctx); err != nil {
			t.Fatal(err)
		}
		page := resultPage(t, s)
		if page.Total != want || page.Counts != (model.MapPassageCounts{Forward: want, Reverse: 1}) {
			t.Fatalf("filters %v: %+v", filters, page)
		}
	}
	check(nil, 2)
	check(map[string]string{"sport_type": "running,multisport"}, 1)
}

func TestMapPassageResultDetailRequiresChosenRecording(t *testing.T) {
	req := model.MapSearch{Direction: "forward", Sort: "date", Order: "desc", Limit: 50}
	primary := resultSource("main", passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{16, 80, 2}, passageSample{24, 120, 3})
	secondary := primary
	secondary.DeviceID, secondary.ActivityID = "secondary", "secondary"
	secondary.AllowEdge = func(_, b CheckpointPosition) bool { return b.Index != 2 }
	page := resultPage(t, passageResults(t, req, secondary))
	if len(page.Items) != 1 || page.Items[0].DistanceM != nil || page.Items[0].ElevationGainM != nil {
		t.Fatal("masked gap supplied metrics")
	}
	req.PassageID = page.Items[0].ID
	req.OutingID, req.PassageRevision = page.Items[0].OutingID, page.Items[0].PassageRevision
	unmasked := secondary
	unmasked.AllowEdge = primary.AllowEdge
	if got, err := passageResults(t, req, unmasked).response(t.Context()); got != nil || !errors.Is(err, ErrMapSearchChanged) {
		t.Fatalf("changed metrics accepted: %v, %v", got, err)
	}
	for _, sources := range [][]mapPassageSource{{secondary, primary}, {primary, secondary}} {
		got, err := passageResults(t, req, sources...).response(t.Context())
		if got != nil || !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("unselected detail: %v, %v", got, err)
		}
	}
	got, err := passageResults(t, req, secondary).response(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := got.(*model.MapSearchDetail)
	if d.ID != req.PassageID || len(d.Lines) != 1 || d.Lines[0].TrackID != "secondary" ||
		math.Abs(d.BBox[0]-checkpointX(30)) > 1e-10 || math.Abs(d.BBox[2]-checkpointX(90)) > 1e-10 {
		t.Fatalf("detail: %+v", d)
	}
	var geometry struct {
		Type        string
		Coordinates [][][2]float64
	}
	if err := json.Unmarshal(d.Lines[0].Geometry, &geometry); err != nil || geometry.Type != "MultiLineString" ||
		len(geometry.Coordinates) != 2 || geometry.Coordinates[0][1][0] != checkpointX(40) || geometry.Coordinates[1][0][0] != checkpointX(80) {
		t.Fatalf("detail joined a hidden edge: %v, %v", geometry, err)
	}
	req.Direction = "reverse"
	if _, err := passageResults(t, req, secondary).response(t.Context()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("detail in other direction: %v", err)
	}
}

func TestMapPassageResultRevisionIncludesOffPageGeometry(t *testing.T) {
	req := model.MapSearch{Direction: "forward", Sort: "date", Order: "desc", Limit: 1}
	src := resultSource("a", passageSample{0, 0, 0}, passageSample{8, 40, 0}, passageSample{12, 60, 0}, passageSample{16, 80, 0}, passageSample{24, 120, 0})
	later := resultSource("b", passageSample{100, 0, 0}, passageSample{148, 120, 0})
	src.AllowEdge = func(_, b CheckpointPosition) bool { return b.Index != 2 }
	old := passageResults(t, req, src, later)
	page := resultPage(t, old)
	detail := req
	item := resultPage(t, passageResults(t, req, src)).Items[0]
	detail.PassageID, detail.OutingID, detail.PassageRevision = item.ID, item.OutingID, item.PassageRevision
	req.Revision, req.Offset = page.Revision, 1
	src.AllowEdge = func(_, b CheckpointPosition) bool { return b.Index != 3 }
	if got, err := passageResults(t, detail, src).response(t.Context()); got != nil || !errors.Is(err, ErrMapSearchChanged) {
		t.Fatalf("changed geometry accepted for detail: %v, %v", got, err)
	}
	changed := passageResults(t, req, src, later)
	if got, err := changed.response(t.Context()); got != nil || !errors.Is(err, ErrMapSearchChanged) {
		t.Fatalf("different mask accepted: %v, %v", got, err)
	}
	if !reflect.DeepEqual(old.rows[1].item, changed.rows[1].item) {
		t.Fatal("fixture changed more than geometry")
	}
}

func TestMapPassageResultOrder(t *testing.T) {
	row := func(id, outing, activity string, start, occurrence int, meters *float64) *mapPassageRow {
		return &mapPassageRow{activityID: activity, item: model.MapPassageItem{ID: id, OutingID: outing, Occurrence: occurrence, StartedAt: checkpointSecond(start), DistanceM: meters}}
	}
	rows := []*mapPassageRow{
		row("missing", "a", "a", 9, 1, nil), row("short", "a", "a", 1, 1, new(0.0)),
		row("older", "a", "a", 2, 1, new(2.0)), row("other", "b", "a", 3, 1, new(2.0)),
		row("leg", "a", "b", 3, 1, new(2.0)), row("repeat", "a", "a", 3, 2, new(2.0)), row("first", "a", "a", 3, 1, new(2.0)),
	}
	for order, want := range map[string]string{"desc": "first repeat leg other older short missing", "asc": "short first repeat leg other older missing"} {
		s := mapPassageResult{req: model.MapSearch{Order: order, Sort: "distance"}}
		slices.SortFunc(rows, s.compare)
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.item.ID)
		}
		if strings.Join(ids, " ") != want {
			t.Fatalf("%s: %v", order, ids)
		}
	}
}

func TestMapPassageResultAbort(t *testing.T) {
	s := passageResults(t, model.MapSearch{Direction: "forward", Limit: 1})
	src := resultSource("a", passageSample{0, 0, 0}, passageSample{24, 120, 0})
	s.retained = mapPassageResultBudget - mapPassageCandidateBytes
	if err := s.visit(t.Context(), src); !errors.Is(err, ErrMapPassageLimit) {
		t.Fatalf("over budget: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.visit(ctx, src); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search: %v", err)
	}
	if result, err := s.response(ctx); result != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled response: %v, %v", result, err)
	}
}
