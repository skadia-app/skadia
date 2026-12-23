package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopViewInventory(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	insertGearForUsageTest(t, db, owner, "Tour")
	foreign := insertGearForUsageTest(t, db, other, "Tour")
	q := WorkshopQuery{Limit: 1}
	first, err := db.WorkshopView(t.Context(), owner, q)
	if err != nil || first.Revision == "" || first.Zone != "UTC" || first.Activated || first.Counts.Items != 2 || len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("unactivated inventory %+v, %v", first, err)
	}
	q.Cursor = first.NextCursor
	next, err := db.WorkshopView(t.Context(), owner, q)
	if err != nil || len(next.Items) != 1 || first.Items[0].Target == next.Items[0].Target || next.NextCursor != "" {
		t.Fatalf("next page %+v, %v", next, err)
	}
	if _, err := db.WorkshopView(t.Context(), other, q); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("wrong owner: %v", err)
	}
	if _, err := db.WorkshopView(t.Context(), owner, WorkshopQuery{Gear: foreign}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("wrong gear: %v", err)
	}
	if _, err := db.WorkshopView(t.Context(), owner, WorkshopQuery{Limit: 1, Search: "Tour", Cursor: q.Cursor}); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("changed selection: %v", err)
	}
	insertActivityForUsageTest(t, db, owner, gear, 12000, 60, 90, 25, 20)
	if _, err := db.WorkshopView(t.Context(), owner, q); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("changed revision: %v", err)
	}
}

func workshopViewDay(month time.Month, day int) time.Time {
	return time.Date(2025, month, day, 10, 0, 0, 0, time.UTC)
}

func workshopViewFixture(t *testing.T, changes []workshop.Change, rows []workshop.Assignment) *workshopSnapshot {
	t.Helper()
	at := workshopViewDay(1, 1)
	s := &workshopSnapshot{owner: "owner", revision: "5", zone: "UTC", takeover: &at, assignments: rows,
		items: []WorkshopItem{{Target: workshopGear("a"), Name: "Tour"}, {Target: workshopGear("b"), Name: "Road"}, {Target: workshopPart("p"), Name: "Tyre", Number: 12}, {Target: workshopPart("r"), Name: "Tyre", Number: 27}, {Target: workshopPart("wheel"), Name: "Wheel", Number: 28}}, byTarget: map[workshop.Target]WorkshopItem{}}
	for i, item := range s.items {
		item.Review = "none"
		s.items[i] = item
		s.byTarget[item.Target] = item
	}
	for i, c := range changes {
		data, err := json.Marshal(workshop.Effects{Moves: c.Moves})
		if err != nil {
			t.Fatal(err)
		}
		s.history = append(s.history, workshop.Operation{ID: fmt.Sprint(i), RequestID: "request", Version: 1, Sequence: int64(i + 1), Kind: "move", Source: "manual", At: c.At, Target: workshopPart(c.Moves[0].PartID), Data: data})
	}
	p, err := workshop.Replay(s.history)
	if err != nil {
		t.Fatal(err)
	}
	s.projection = p
	return s
}

func workshopViewUse(gear, id string, at time.Time, distance, gain float64) workshop.Assignment {
	return workshop.Assignment{GearID: gear, ActivityID: id, StartedAt: at, DistanceM: &distance, ElevationGainM: &gain}
}

func workshopViewRead(t *testing.T, s *workshopSnapshot, q WorkshopQuery) WorkshopView {
	t.Helper()
	v, err := s.view(q, workshopViewDay(12, 31))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWorkshopViewTransfer(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a"}}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "p"}}},
		{At: workshopViewDay(3, 1), Moves: []workshop.Move{{PartID: "p", GearID: "b"}}},
		{At: workshopViewDay(4, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a"}}},
	}, []workshop.Assignment{
		workshopViewUse("a", "1", workshopViewDay(1, 2), 30000, 600), workshopViewUse("a", "2", workshopViewDay(2, 2), 40000, 900),
		workshopViewUse("b", "3", workshopViewDay(3, 2), 20000, 350), workshopViewUse("a", "4", workshopViewDay(4, 2), 10000, 150),
	})
	v := workshopViewRead(t, s, WorkshopQuery{Part: "p", Gear: "a", Section: "evidence", Limit: 1})
	if v.Part.Lifetime[workshop.DistanceM].Value != 60000 || v.Part.Lifetime[workshop.ElevationGainM].Value != 1100 ||
		v.Part.Totals[workshop.DistanceM].Value != 40000 || v.Part.Totals[workshop.ElevationGainM].Value != 750 ||
		v.Part.SinceMount[workshop.DistanceM].Value != 10000 || v.Part.SinceMount[workshop.ElevationGainM].Value != 150 ||
		v.Gear.Totals[workshop.DistanceM].Value != 80000 || v.Counts.Evidence != 2 || len(v.Evidence) != 1 || v.NextCursor == "" {
		t.Fatalf("transfer: %+v", v)
	}
	q := WorkshopQuery{Part: "p", From: "2025-03-01", Through: "2025-04-30", Section: "evidence"}
	v = workshopViewRead(t, s, q)
	if v.Part.Totals[workshop.DistanceM].Value != 30000 || v.Part.Totals[workshop.ElevationGainM].Value != 500 || len(v.Evidence) != 2 || v.Evidence[0].ActivityID != "3" {
		t.Fatalf("across locations: %+v", v)
	}
	q.From, q.Through = "", ""
	q.Activity = "3"
	v = workshopViewRead(t, s, q)
	if len(v.Evidence) != 3 || v.Part.At.GearID != "b" || v.Part.Today.GearID != "a" {
		t.Fatal(v.Counts)
	}
}

func TestWorkshopViewClipping(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "p"}, {PartID: "r", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(4, 1), Moves: []workshop.Move{{PartID: "r"}, {PartID: "p", GearID: "a", Slot: "front"}}},
	}, []workshop.Assignment{
		workshopViewUse("a", "1", workshopViewDay(1, 1), 30000, 600),
		workshopViewUse("a", "2", workshopViewDay(4, 15), 20000, 350),
		workshopViewUse("a", "3", workshopViewDay(4, 16), 10000, 150),
	})
	q := WorkshopQuery{View: "history", Section: "intervals", Gear: "a", From: "2025-01-15", Through: "2025-04-15", AsOf: "2025-03-01"}
	v := workshopViewRead(t, s, q)
	if v.Counts.Items != 2 || len(v.Intervals) != 3 || !v.Intervals[0].ContinuesBefore || !v.Intervals[1].AtAsOf || v.Intervals[1].Totals[workshop.DistanceM].Value != 0 ||
		!v.Intervals[2].ContinuesAfter || v.Intervals[2].Totals[workshop.DistanceM].Value != 20000 || !v.Intervals[2].Visible.End.Equal(v.Range.End) {
		t.Fatalf("bars: %+v", v.Intervals)
	}
	q.Interval = v.Intervals[2].Start.Format(time.RFC3339Nano)
	q.Part = "p"
	q.Section = "evidence"
	v = workshopViewRead(t, s, q)
	if len(v.Evidence) != 1 || v.Evidence[0].ActivityID != "2" || v.IntervalTotals[workshop.DistanceM].Value != 20000 {
		t.Fatal(v.Evidence)
	}
	q.From, q.Through = "", ""
	v = workshopViewRead(t, s, q)
	if len(v.Evidence) != 2 || v.Evidence[1].ActivityID != "3" || v.IntervalTotals[workshop.DistanceM].Value != 30000 {
		t.Fatal(v.Evidence)
	}
}

func TestWorkshopViewSessionComparison(t *testing.T) {
	a := workshopViewUse("a", "leg1", workshopViewDay(3, 29), 12000, 100)
	b := workshopViewUse("a", "leg2", workshopViewDay(3, 30), 8000, 200)
	a.ParentID, b.ParentID = "whole", "whole"
	s := workshopViewFixture(t, nil, []workshop.Assignment{a, b, workshopViewUse("a", "whole", workshopViewDay(3, 28), 50000, 500)})
	s.zone = "Europe/Berlin"
	q := WorkshopQuery{View: "compare", Gear: "a", Section: "evidence", From: "2025-03-30", Through: "2025-03-30", SecondFrom: "2025-03-29", SecondThrough: "2025-03-29"}
	v := workshopViewRead(t, s, q)
	if v.Range.End.Sub(v.Range.Start) != 23*time.Hour || v.Gear.Totals[workshop.DistanceM].Value != 8000 || v.Gear.Totals[workshop.Uses].Value != 0 ||
		v.Gear.SecondTotals[workshop.DistanceM].Value != 12000 || len(v.Evidence) != 1 || v.Evidence[0].FirstActivityID != "leg1" {
		t.Fatal(v)
	}
	q.From, q.Through = "", ""
	v = workshopViewRead(t, s, q)
	if len(v.Evidence) != 3 || !v.Evidence[0].Suppressed || v.Gear.Lifetime[workshop.DistanceM].Value != 20000 {
		t.Fatal(v.Evidence)
	}
	// The session is one use on two days, one of them in each period.
	if v.Gear.Lifetime[workshop.Uses].Value != 1 || v.Gear.Lifetime[workshop.UseDays].Value != 2 || v.Gear.SecondTotals[workshop.UseDays].Value != 1 {
		t.Fatal(v.Gear.Lifetime)
	}
	// 23:30 UTC is the next day in the account's zone.
	s.assignments = append(s.assignments, workshopViewUse("a", "late", time.Date(2025, 3, 30, 23, 30, 0, 0, time.UTC), 1000, 0))
	if v = workshopViewRead(t, s, q); v.Gear.Lifetime[workshop.UseDays].Value != 3 {
		t.Fatal(v.Gear.Lifetime[workshop.UseDays])
	}
}

type workshopViewTrace struct{ queries atomic.Int64 }

func (tr *workshopViewTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	tr.queries.Add(1)
	return ctx
}
func (*workshopViewTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestWorkshopViewQueryCount(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	tr := &workshopViewTrace{}
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &DB{Pool: pool}
	var baseline int64
	for _, n := range []int{1, 200} {
		owner := insertTestUser(t, db)
		if _, err := pool.Exec(t.Context(), `INSERT INTO gear_components(user_id,name,type,status)
 SELECT $1,'Wheel','wheel','stored' FROM generate_series(1,$2::integer)`, owner, n); err != nil {
			t.Fatal(err)
		}
		// One photo per part: thumbnails must not add a query per row.
		if _, err := pool.Exec(t.Context(), `INSERT INTO gear_documents(user_id,component_id,doc_type,original_filename,content_type,file_size_bytes)
 SELECT user_id,id,'photo','wheel.jpg','image/jpeg',1 FROM gear_components WHERE user_id=$1`, owner); err != nil {
			t.Fatal(err)
		}
		var times []time.Duration
		var size int
		for range 20 {
			tr.queries.Store(0)
			start := time.Now()
			v, err := db.WorkshopView(t.Context(), owner, WorkshopQuery{Limit: 200})
			if err != nil || v.Counts.Items != n || len(v.Items) != n {
				t.Fatalf("parts=%d: %+v %v", n, v.Counts, err)
			}
			if v.Items[n-1].PhotoDocumentID == "" {
				t.Fatalf("parts=%d: missing photo", n)
			}
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			size = len(data)
			times = append(times, time.Since(start))
			if baseline == 0 {
				baseline = tr.queries.Load()
			}
			if got := tr.queries.Load(); got != baseline {
				t.Fatalf("%d parts: %d queries, want %d", n, got, baseline)
			}
		}
		slices.Sort(times)
		t.Logf("%d parts, %d queries, %d bytes, p50=%s p95=%s including JSON", n, baseline, size, times[9], times[18])
	}
}

func TestWorkshopViewBalanceAndRoleEvidence(t *testing.T) {
	first := workshopViewUse("a", "old", workshopViewDay(1, 1), 25000, 100)
	second := workshopViewUse("a", "new", workshopViewDay(3, 1), 60000, 200)
	third := workshopViewUse("a", "unclear", workshopViewDay(4, 1), 5000, 350)
	third.AssignmentID = "primary"
	third.RoleKey = "primary"
	third.DistanceMOverride = new(0.0)
	extra := third
	extra.AssignmentID = "secondary"
	extra.RoleKey = "extra"
	extra.DistanceMOverride = new(8000.0)
	s := workshopViewFixture(t, nil, []workshop.Assignment{first, second, third, extra})
	target := workshopGear("a")
	s.projection.Openings[target] = map[workshop.Metric]workshop.Opening{
		workshop.DistanceM: {Target: target, At: workshopViewDay(2, 1), Value: 500000, Source: "manual"},
	}
	q := WorkshopQuery{Gear: "a", Section: "evidence", Limit: 2}
	v := workshopViewRead(t, s, q)
	d := v.Gear.Totals[workshop.DistanceM]
	if d.Value != 560000 || d.Source != workshop.FromOpening || d.Before.Value != 25000 || !d.Conflict || v.Gear.Totals[workshop.ElevationGainM].Value != 650 || v.Counts.Evidence != 3 || len(v.Evidence) != 2 || !slices.Equal(v.Evidence[0].CoveredByOpening, []workshop.Metric{workshop.DistanceM}) || v.NextCursor == "" {
		t.Fatalf("balance: %+v %+v", d, v.Evidence)
	}
	q.Cursor = v.NextCursor
	v = workshopViewRead(t, s, q)
	if len(v.Evidence) != 1 || v.Evidence[0].Readings[workshop.DistanceM].Source != workshop.Conflicting || len(v.Evidence[0].Overrides) != 2 || *v.Evidence[0].Overrides[0].DistanceM != 0 || v.NextCursor != "" {
		t.Fatal(v.Evidence)
	}
	s.revision = "6"
	if _, err := s.view(q, workshopViewDay(12, 31)); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("old revision: %v", err)
	}
}

// The inventory lists gear before parts. Filtering by kind must happen
// before the page boundary, so a full page of gear cannot hide every part.
func TestWorkshopViewKindBeforeLimit(t *testing.T) {
	db := mapLayerTestDB(t)
	owner := insertTestUser(t, db)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) SELECT $1,'Gear '||i,'bike','bike' FROM generate_series(1,201) i`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) SELECT $1,'Part '||i,'bike.tire','stored' FROM generate_series(1,3) i`, owner); err != nil {
		t.Fatal(err)
	}
	all, err := db.WorkshopView(ctx, owner, WorkshopQuery{Limit: 200})
	if err != nil || all.Counts.Items != 204 || len(all.Items) != 200 || all.NextCursor == "" || all.Items[199].Target.Kind != workshop.GearTarget {
		t.Fatalf("unfiltered: %+v %v", all.Counts, err)
	}
	parts, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: "part", Limit: 200})
	if err != nil || parts.Counts.Items != 3 || len(parts.Items) != 3 || parts.NextCursor != "" {
		t.Fatalf("parts: %+v %v", parts.Counts, err)
	}
	for _, row := range parts.Items {
		if row.Target.Kind != workshop.PartTarget {
			t.Fatalf("gear row in part list: %+v", row.Target)
		}
	}
	q := WorkshopQuery{Kind: "gear", Limit: 200}
	gear, err := db.WorkshopView(ctx, owner, q)
	if err != nil || gear.Counts.Items != 201 || len(gear.Items) != 200 || gear.NextCursor == "" {
		t.Fatalf("gear: %+v %v", gear.Counts, err)
	}
	q.Cursor = gear.NextCursor
	rest, err := db.WorkshopView(ctx, owner, q)
	if err != nil || rest.Counts.Items != 201 || len(rest.Items) != 1 || rest.Items[0].Target.Kind != workshop.GearTarget || rest.NextCursor != "" {
		t.Fatalf("gear page 2: %+v %v", rest.Counts, err)
	}
	// The cursor is bound to the complete selection, including the kind.
	q.Kind = "part"
	if _, err := db.WorkshopView(ctx, owner, q); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("cursor reused for another kind: %v", err)
	}
	if _, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: "component"}); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
	searched, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: "gear", Search: "Part"})
	if err != nil || searched.Counts.Items != 0 || len(searched.Items) != 0 {
		t.Fatalf("kind and search: %+v %v", searched.Counts, err)
	}
}

func TestWorkshopViewPhotos(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	ctx := t.Context()
	bike := insertGearForUsageTest(t, db, owner, "Tour")
	plain := insertGearForUsageTest(t, db, owner, "Road")
	foreign := insertGearForUsageTest(t, db, other, "Tour")
	var part, bare string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Tyre','bike.tire','stored') RETURNING id`, owner).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Chain','bike.chain','stored') RETURNING id`, owner).Scan(&bare); err != nil {
		t.Fatal(err)
	}
	doc := func(user string, gear, component any, docType, contentType string, age time.Duration) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_documents(user_id,gear_id,component_id,doc_type,original_filename,content_type,file_size_bytes,created_at)
 VALUES($1,$2,$3,$4,'file',$5,1,now()-$6::interval) RETURNING id`, user, gear, component, docType, contentType, age.String()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	doc(owner, bike, nil, "receipt", "image/jpeg", 4*time.Hour)
	doc(owner, bike, nil, "photo", "application/pdf", 4*time.Hour)
	first := doc(owner, bike, nil, "photo", "image/jpeg", 3*time.Hour)
	doc(owner, bike, nil, "photo", "image/png", time.Hour)
	// Older than the gear photo: a document naming a part belongs to the part.
	partPhoto := doc(owner, bike, part, "photo", "image/webp", 3*time.Hour+30*time.Minute)
	doc(other, foreign, nil, "photo", "image/jpeg", 5*time.Hour)
	doc(owner, plain, nil, "manual", "application/pdf", time.Hour)

	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Limit: 200})
	if err != nil || v.Counts.Items != 4 {
		t.Fatalf("inventory: %+v %v", v.Counts, err)
	}
	want := map[string]string{bike: first, plain: "", part: partPhoto, bare: ""}
	for _, row := range v.Items {
		if row.PhotoDocumentID != want[row.Target.ID] {
			t.Errorf("%s %s: photo %q, want %q", row.Target.Kind, row.Name, row.PhotoDocumentID, want[row.Target.ID])
		}
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Part: part})
	if err != nil || v.Part == nil || v.Part.PhotoDocumentID != partPhoto {
		t.Fatalf("part header: %+v %v", v.Part, err)
	}
	v, err = db.WorkshopView(ctx, other, WorkshopQuery{})
	if err != nil || len(v.Items) != 1 || v.Items[0].PhotoDocumentID == "" || v.Items[0].PhotoDocumentID == first {
		t.Fatalf("other owner: %+v %v", v.Items, err)
	}
}

// Rows without a photo keep the response shape of older servers.
func TestWorkshopRowPhotoOmittedWhenAbsent(t *testing.T) {
	data, err := json.Marshal(WorkshopRow{Target: workshopPart("p"), Name: "Tyre"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["photoDocumentId"]; ok {
		t.Fatalf("empty photo serialized: %s", data)
	}
	data, err = json.Marshal(WorkshopRow{PhotoDocumentID: "doc"})
	if err != nil || !json.Valid(data) || !strings.Contains(string(data), `"photoDocumentId":"doc"`) {
		t.Fatalf("photo: %s %v", data, err)
	}
}

// The part group filter applies before the page boundary, like the other
// item filters, and the view lists the groups available for the remaining
// filters, so a selected group never hides the others from the choice.
func TestWorkshopViewTypeGroupBeforeLimit(t *testing.T) {
	db := mapLayerTestDB(t)
	owner := insertTestUser(t, db)
	ctx := t.Context()
	insertGearForUsageTest(t, db, owner, "Tour")
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) SELECT $1,'Chain '||i,'bike.chain','stored' FROM generate_series(1,201) i`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES
		($1,'Front','bike.front_tire','stored'),($1,'Spare','bike.tire','stored'),($1,'Odd','legacy.widget','stored')`, owner); err != nil {
		t.Fatal(err)
	}
	all, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: "part", Limit: 200})
	if err != nil || all.Counts.Items != 204 || len(all.Items) != 200 || !slices.Equal(all.TypeGroups, []string{"bike.chain", "bike.tire", workshopOtherGroup}) {
		t.Fatalf("unfiltered: %+v %v %v", all.Counts, all.TypeGroups, err)
	}
	// A subtype belongs to the group of its root type.
	tires, err := db.WorkshopView(ctx, owner, WorkshopQuery{TypeGroup: "bike.tire", Limit: 200})
	if err != nil || tires.Counts.Items != 2 || len(tires.Items) != 2 || tires.NextCursor != "" || len(tires.TypeGroups) != 3 {
		t.Fatalf("tires: %+v %v %v", tires.Counts, tires.TypeGroups, err)
	}
	for _, row := range tires.Items {
		if row.Target.Kind != workshop.PartTarget || (row.TypeKey != "bike.tire" && row.TypeKey != "bike.front_tire") {
			t.Fatalf("row outside the group: %+v", row.WorkshopItem)
		}
	}
	other, err := db.WorkshopView(ctx, owner, WorkshopQuery{TypeGroup: workshopOtherGroup})
	if err != nil || other.Counts.Items != 1 || len(other.Items) != 1 || other.Items[0].Name != "Odd" {
		t.Fatalf("unknown type: %+v %v", other.Counts, err)
	}
	q := WorkshopQuery{TypeGroup: "bike.chain", Limit: 200}
	chains, err := db.WorkshopView(ctx, owner, q)
	if err != nil || chains.Counts.Items != 201 || len(chains.Items) != 200 || chains.NextCursor == "" {
		t.Fatalf("chains: %+v %v", chains.Counts, err)
	}
	q.Cursor = chains.NextCursor
	rest, err := db.WorkshopView(ctx, owner, q)
	if err != nil || len(rest.Items) != 1 || rest.Items[0].TypeKey != "bike.chain" || rest.NextCursor != "" {
		t.Fatalf("chains page 2: %+v %v", rest.Counts, err)
	}
	// The cursor is bound to the complete selection, including the group.
	q.TypeGroup = "bike.tire"
	if _, err := db.WorkshopView(ctx, owner, q); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("cursor reused for another group: %v", err)
	}
	// Gear rows belong to no group; search combines with the group.
	gear, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: "gear", TypeGroup: "bike.chain"})
	if err != nil || gear.Counts.Items != 0 || len(gear.TypeGroups) != 0 {
		t.Fatalf("gear in a part group: %+v %v %v", gear.Counts, gear.TypeGroups, err)
	}
	searched, err := db.WorkshopView(ctx, owner, WorkshopQuery{TypeGroup: "bike.tire", Search: "spare"})
	if err != nil || searched.Counts.Items != 1 || searched.Items[0].Name != "Spare" {
		t.Fatalf("group and search: %+v %v", searched.Counts, err)
	}
	for _, group := range []string{"bike.unknown_group", "Bike.Chain"} {
		if _, err := db.WorkshopView(ctx, owner, WorkshopQuery{TypeGroup: group}); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("unknown group %q: %v", group, err)
		}
	}
}

// Status counts describe the list for every other filter, so a selected
// status never changes them; the listed groups follow the selected status.
func TestWorkshopViewStatusCounts(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(1, 2), Moves: []workshop.Move{{PartID: "p", ParentID: "wheel", Slot: "tire", Positions: map[string]string{"front": "front-tire"}}}},
		{At: workshopViewDay(1, 3), Moves: []workshop.Move{{PartID: "r", GearID: "b", Slot: "front"}}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "r"}}},
	}, nil)
	s.catalog = gear.AccountCatalog{GearSchema: gear.Schema}
	for i, item := range s.items {
		item.TypeKey = map[string]string{"p": "bike.front_tire", "r": "bike.chain", "wheel": "bike.wheel"}[item.Target.ID]
		s.items[i] = item
		s.byTarget[item.Target] = item
	}
	want := map[string]int{"all": 3, "available": 1, "active": 0, "new": 0, "stored": 1, "mounted": 2, "retired": 0, "consumed": 0, "unknown": 0}
	for _, status := range []string{"", "available", "mounted", "retired"} {
		v := workshopViewRead(t, s, WorkshopQuery{Kind: "part", Status: status})
		if !maps.Equal(v.StatusCounts, want) {
			t.Fatalf("status %q counts: %v", status, v.StatusCounts)
		}
		if v.Counts.Items != want[cmp.Or(status, "all")] || len(v.Items) != v.Counts.Items {
			t.Fatalf("status %q items: %+v", status, v.Counts)
		}
		groups := map[string][]string{"": {"bike.chain", "bike.tire", "bike.wheel"}, "available": {"bike.chain"},
			"mounted": {"bike.tire", "bike.wheel"}, "retired": {}}[status]
		if !slices.Equal(v.TypeGroups, groups) {
			t.Fatalf("status %q groups: %v", status, v.TypeGroups)
		}
	}
	if v := workshopViewRead(t, s, WorkshopQuery{Kind: "part", Status: "available"}); v.Items[0].Target.ID != "r" || !v.Items[0].Today.Free {
		t.Fatalf("available part: %+v", v.Items)
	}
	// The selected group narrows the counts like any other filter.
	if v := workshopViewRead(t, s, WorkshopQuery{Kind: "part", TypeGroup: "bike.chain"}); v.StatusCounts["all"] != 1 || v.StatusCounts["available"] != 1 || v.StatusCounts["mounted"] != 0 || v.Counts.Items != 1 {
		t.Fatalf("group counts: %v", v.StatusCounts)
	}
	if _, err := s.view(WorkshopQuery{Status: "all"}, workshopViewDay(12, 31)); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("status all: %v", err)
	}
}

// The purchase condition is reported apart from the place of a part, and the
// entries waiting for a decision are counted beyond the requested page.
func TestWorkshopViewConditionAndReviews(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "front"}}},
	}, nil)
	s.catalog = gear.AccountCatalog{GearSchema: gear.Schema}
	types := map[string]string{"a": "bike", "b": "no_such_type", "p": "bike.tire", "r": "bike.chain", "wheel": "bike.wheel"}
	for i, item := range s.items {
		item.TypeKey = types[item.Target.ID]
		switch item.Target.ID {
		case "wheel":
			item.metadata.Condition = "used"
		case "p":
			item.metadata.Condition = "new"
		case "r":
			item.Review = workshop.ReviewPending
		}
		s.items[i] = item
		s.byTarget[item.Target] = item
	}
	v := workshopViewRead(t, s, WorkshopQuery{Limit: 200})
	got := map[string]string{}
	for _, row := range v.Items {
		got[row.Target.ID] = row.Condition
	}
	if want := map[string]string{"a": "", "b": "", "p": "new", "r": "", "wheel": "used"}; !maps.Equal(got, want) {
		t.Fatalf("conditions: %v", got)
	}
	if v := workshopViewRead(t, s, WorkshopQuery{Limit: 1}); v.Counts.Reviews != 2 || len(v.Items) != 1 {
		t.Fatalf("reviews: %+v", v.Counts)
	}
}

func TestWorkshopViewEvidenceOrder(t *testing.T) {
	s := workshopViewFixture(t, nil, []workshop.Assignment{
		workshopViewUse("a", "1", workshopViewDay(1, 2), 1, 1), workshopViewUse("a", "2", workshopViewDay(2, 2), 1, 1), workshopViewUse("a", "3", workshopViewDay(3, 2), 1, 1)})
	q := WorkshopQuery{View: "history", Section: "evidence", Gear: "a", Order: "desc", Limit: 2}
	var got []string
	for {
		v := workshopViewRead(t, s, q)
		for _, e := range v.Evidence {
			got = append(got, e.ActivityID)
		}
		if q.Cursor = v.NextCursor; q.Cursor == "" {
			break
		}
	}
	if !slices.Equal(got, []string{"3", "2", "1"}) {
		t.Fatalf("newest first: %v", got)
	}
}
