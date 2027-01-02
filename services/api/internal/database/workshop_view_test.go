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

	"github.com/google/uuid"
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

func TestWorkshopViewActivated(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	foreign := insertGearForUsageTest(t, db, other, "Road")
	foreignActivity := insertActivityForUsageTest(t, db, other, foreign, 5, 7, 10, 2, 3)
	ctx := t.Context()
	var part string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Wheel','bike.wheel','stored') RETURNING id`, owner).Scan(&part); err != nil {
		t.Fatal(err)
	}
	activity := insertActivityForUsageTest(t, db, owner, gear, 12000, 60, 90, 25, 20)
	start := time.Date(2025, 10, 26, 1, 30, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, "UPDATE activities SET started_at=$1 WHERE id=$2", start, activity); err != nil {
		t.Fatal(err)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	before := start.Add(-time.Hour)
	data, err := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: part, GearID: gear, Slot: "front"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: v.Revision, Changes: []WorkshopChange{
		{Kind: "takeover", At: before, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
		{Kind: "move", At: start, Order: 1, Target: WorkshopRef{Kind: "part", ID: part}, Data: data},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, req); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		q    WorkshopQuery
		want error
	}{
		{WorkshopQuery{Activity: foreignActivity}, ErrWorkshopTarget},
		{WorkshopQuery{Part: uuid.NewString()}, ErrWorkshopTarget},
		{WorkshopQuery{Gear: gear, From: "2025-02-01", Through: "2025-01-02"}, ErrWorkshopInvalid},
		{WorkshopQuery{Limit: 201}, ErrWorkshopInvalid},
		{WorkshopQuery{Activity: activity, AsOf: "2025-10-26"}, ErrWorkshopInvalid},
	} {
		if _, err = db.WorkshopView(ctx, owner, test.q); !errors.Is(err, test.want) {
			t.Fatalf("query %+v: %v", test.q, err)
		}
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: gear, Activity: activity})
	if err != nil || v.Zone != "Europe/Berlin" || !v.Activated || !v.AsOf.Equal(start) || len(v.Items) != 1 || v.Items[0].At.Position != "front" || v.Items[0].Totals[workshop.DistanceM].Value != 12000 {
		t.Fatalf("second occurrence: %+v %v", v, err)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: gear, AsOf: "2025-10-26T02:30:00+02:00"})
	if err != nil || len(v.Items) != 0 {
		t.Fatalf("first occurrence: %+v %v", v, err)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{View: "history", Section: "operations"})
	if err != nil || len(v.Operations) != 2 || string(v.Operations[0].Data) != "{}" {
		t.Fatalf("unexpected journal %+v %v", v.Operations, err)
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

func TestWorkshopViewNestedPositions(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{
			{PartID: "wheel", GearID: "a", Slot: "front"},
			{PartID: "p", ParentID: "wheel", Slot: "rim", Positions: map[string]string{"front": "front-tire", "back": "rear-tire"}},
		}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "back"}}},
		{At: workshopViewDay(3, 1), Moves: []workshop.Move{{PartID: "wheel"}}},
		{At: workshopViewDay(4, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "b", Slot: "back"}}},
	}, []workshop.Assignment{workshopViewUse("a", "1", workshopViewDay(1, 2), 12000, 100), workshopViewUse("a", "2", workshopViewDay(2, 2), 8000, 200), workshopViewUse("b", "3", workshopViewDay(4, 2), 10000, 300)})
	q := WorkshopQuery{Gear: "a", Search: "#12", Mount: "former", Position: "front-tire", AsOf: "2025-03-10"}
	v := workshopViewRead(t, s, q)
	if len(v.Items) != 1 || v.Items[0].Today.GearID != "b" || v.Items[0].At.ParentID != "wheel" || v.Items[0].At.Free || v.Items[0].At.GearID != "" ||
		v.Items[0].Totals[workshop.DistanceM].Value != 12000 || v.Items[0].SinceDirect[workshop.DistanceM].Value != 30000 ||
		v.Items[0].SinceMount[workshop.DistanceM].Value != 10000 || v.Gear.Totals[workshop.DistanceM].Value != 20000 {
		t.Fatalf("position and storage: %+v", v)
	}
	q.Position = ""
	v = workshopViewRead(t, s, q)
	if v.Items[0].Group.Position != "rear-tire" || v.Items[0].Totals[workshop.DistanceM].Value != 20000 || v.Counts.Intervals != 2 {
		t.Fatal(v.Items)
	}
	v = workshopViewRead(t, s, WorkshopQuery{Gear: "a", Part: "p", Section: "operations"})
	if len(v.Operations) != 3 || v.Operations[2].Target.ID != "wheel" {
		t.Fatalf("indirect changes: %+v", v.Operations)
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

func TestWorkshopViewOperationsNewestFirst(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a"}}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "p"}}},
		{At: workshopViewDay(3, 1), Moves: []workshop.Move{{PartID: "p", GearID: "b"}}},
		{At: workshopViewDay(4, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a"}}},
	}, nil)
	ids := func(v WorkshopView) []string {
		var out []string
		for _, op := range v.Operations {
			out = append(out, op.ID)
		}
		return out
	}
	q := WorkshopQuery{View: "history", Section: "operations"}
	if v := workshopViewRead(t, s, q); !slices.Equal(ids(v), []string{"0", "1", "2", "3"}) {
		t.Fatalf("ascending: %v", ids(v))
	}
	q.Order, q.Limit = "desc", 3
	v := workshopViewRead(t, s, q)
	if !slices.Equal(ids(v), []string{"3", "2", "1"}) || v.Counts.Operations != 4 || v.NextCursor == "" {
		t.Fatalf("newest first: %v %+v", ids(v), v.Counts)
	}
	q.Cursor = v.NextCursor
	v = workshopViewRead(t, s, q)
	if !slices.Equal(ids(v), []string{"0"}) || v.Counts.Operations != 4 || v.NextCursor != "" {
		t.Fatalf("second page: %v", ids(v))
	}
	// A cursor is bound to its order.
	q.Order = "asc"
	if _, err := s.view(q, workshopViewDay(12, 31)); !errors.Is(err, ErrWorkshopStale) {
		t.Fatalf("cursor reused for another order: %v", err)
	}
	// Filtering by gear happens before paging in both directions.
	v = workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations", Gear: "b", Order: "desc", Limit: 1})
	if !slices.Equal(ids(v), []string{"3"}) || v.Counts.Operations != 2 || v.NextCursor == "" {
		t.Fatalf("one gear: %v %+v", ids(v), v.Counts)
	}
	for _, bad := range []WorkshopQuery{
		{View: "history", Section: "operations", Order: "newest"},
		{Order: "desc"},
		{Section: "events", Order: "desc"},
	} {
		if _, err := s.view(bad, workshopViewDay(12, 31)); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("query %+v: %v", bad, err)
		}
	}
}

// Each operation names the parts that left and came at a place, with the
// readings and activities around it. Two changes at one instant stay apart.
func TestWorkshopViewExchanges(t *testing.T) {
	swap := workshopViewDay(3, 1)
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "front"}, {PartID: "p", ParentID: "wheel", Slot: "rim", Positions: map[string]string{"front": "front-tire"}}}},
		{At: swap, Moves: []workshop.Move{{PartID: "p"}, {PartID: "r", ParentID: "wheel", Slot: "rim", Positions: map[string]string{"front": "front-tire"}}}},
		{At: swap, Moves: []workshop.Move{{PartID: "wheel"}}},
	}, []workshop.Assignment{
		workshopViewUse("a", "1", workshopViewDay(1, 2), 30000, 600), workshopViewUse("a", "2", workshopViewDay(2, 2), 40000, 900),
		workshopViewUse("a", "3", workshopViewDay(3, 2), 5000, 10),
	})
	v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"})
	if len(v.Exchanges["0"]) != 2 || len(v.Exchanges["1"]) != 1 || len(v.Exchanges["2"]) != 1 {
		t.Fatalf("exchanges: %+v", v.Exchanges)
	}
	e := v.Exchanges["1"][0]
	if e.RemovedPartID != "p" || e.MountedPartID != "r" || e.GearID != "a" || e.ParentID != "wheel" || e.Slot != "rim" ||
		!e.RemovedSince.Equal(workshopViewDay(1, 1)) || e.RemovedTotals[workshop.DistanceM].Value != 70000 ||
		e.GearTotals[workshop.DistanceM].Value != 70000 || e.Before.ActivityID != "2" || e.After.ActivityID != "3" || e.Position != "front-tire" {
		t.Fatalf("replacement: %+v", e)
	}
	if e = v.Exchanges["2"][0]; e.RemovedPartID != "wheel" || e.MountedPartID != "" || e.Position != "front" || e.GearID != "a" {
		t.Fatalf("removal: %+v", e)
	}
	if v = workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "intervals"}); v.Exchanges != nil {
		t.Fatalf("other sections: %+v", v.Exchanges)
	}
}

// A counter reading entered later holds usage of an unknown time. Every total
// of a time before it is a minimum, on each page that shows one.
func TestWorkshopViewPeriodsBeforeACounterReading(t *testing.T) {
	read := workshopViewDay(3, 25)
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(4, 1), Moves: []workshop.Move{{PartID: "p"}, {PartID: "r", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(5, 1), Moves: []workshop.Move{{PartID: "r"}, {PartID: "p", GearID: "a", Slot: "front"}}},
	}, []workshop.Assignment{
		workshopViewUse("a", "1", workshopViewDay(3, 20), 100000, 600), workshopViewUse("a", "2", workshopViewDay(5, 2), 40000, 900),
	})
	for i, target := range []workshop.Target{workshopGear("a"), workshopPart("p")} {
		s.history = append(s.history, workshop.Operation{ID: fmt.Sprint("reading", i), RequestID: "reading", Version: 1, Sequence: int64(10 + i), Kind: "opening",
			Source: "manual", At: read, Target: target, Data: json.RawMessage(`{"balances":{"distance_m":5000000}}`)})
	}
	var err error
	if s.projection, err = workshop.Replay(s.history); err != nil {
		t.Fatal(err)
	}
	want := func(name string, totals map[workshop.Metric]workshop.Counter, value float64, gap bool) {
		t.Helper()
		c := totals[workshop.DistanceM]
		if c.Value != value || c.HistoryGap != gap || (c.Certainty == workshop.CertaintyMinimum) != gap || totals[workshop.UseDays].HistoryGap != gap {
			t.Errorf("%s: %+v, want %v with gap %v", name, c, value, gap)
		}
	}
	v := workshopViewRead(t, s, WorkshopQuery{Part: "p", Gear: "a", From: "2025-03-01", Through: "2025-03-30", SecondFrom: "2025-05-01", SecondThrough: "2025-05-30"})
	want("equipment", v.Gear.Totals, 100000, true)
	want("equipment later", v.Gear.SecondTotals, 40000, false)
	want("part", v.Part.Totals, 100000, true)
	want("part later", v.Part.SecondTotals, 40000, false)
	v = workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "intervals", Part: "p"})
	if len(v.Intervals) != 2 {
		t.Fatalf("intervals %+v", v.Intervals)
	}
	want("first mounting", v.Intervals[0].Totals, 100000, true)
	want("second mounting", v.Intervals[1].Totals, 40000, false)
	v = workshopViewRead(t, s, WorkshopQuery{Part: "p", Section: "evidence", Interval: workshopViewDay(1, 1).Format(time.RFC3339Nano)})
	want("chosen mounting", v.IntervalTotals, 100000, true)
	v = workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"})
	want("removed part", v.Exchanges["1"][0].RemovedTotals, 100000, true)
	ledger, err := workshop.BuildLedger(workshop.LedgerInput{Postings: []workshop.CostPosting{
		{ID: "purchase", Kind: workshop.CostPurchase, State: workshop.CostBooked, Target: workshopGear("a"), PayerGearID: "a", At: workshopViewDay(3, 1), Amount: "500", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.usage(s.projection)
	if err != nil {
		t.Fatal(err)
	}
	q := WorkshopQuery{Gear: "a", View: "costs", From: "2025-03-01", Through: "2025-03-30", SecondFrom: "2025-05-01", SecondThrough: "2025-05-30"}
	v = WorkshopView{Zone: "UTC", Now: workshopViewDay(12, 31)}
	if err := v.dates(q); err != nil {
		t.Fatal(err)
	}
	costs, err := s.costView(q, v, usage, workshop.CostLedger{Ledger: ledger})
	if err != nil {
		t.Fatal(err)
	}
	if len(costs.Totals) != 1 || costs.Totals[0].PerKm != nil {
		t.Errorf("costs %+v, want no rate", costs.Totals)
	}
	if first, second := costs.Periods[0], costs.Periods[1]; !first.Usage[workshop.DistanceM].HistoryGap || first.Costs.Totals[0].PerKm != nil || second.Usage[workshop.DistanceM].HistoryGap {
		t.Errorf("periods %+v", costs.Periods)
	}
}

// The local calendar of Apia has no 30 December 2011. Asking for that day
// finds nothing, like any other day without entries.
func TestWorkshopViewOfASkippedDay(t *testing.T) {
	at := time.Date(2011, 12, 1, 12, 0, 0, 0, time.UTC)
	s := workshopViewFixture(t, []workshop.Change{{At: at, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}}},
		[]workshop.Assignment{workshopViewUse("a", "1", time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC), 1000, 1)})
	s.zone, s.projection.Zone = "Pacific/Apia", "Pacific/Apia"
	for _, q := range []WorkshopQuery{
		{Part: "p"}, {Gear: "a", View: "equipment"}, {Part: "p", View: "history", Section: "intervals"}, {Part: "p", Section: "evidence"},
		{Gear: "a", View: "costs"}, {View: "history", Section: "operations"},
	} {
		q.From, q.Through = "2011-12-30", "2011-12-30"
		v := workshopViewRead(t, s, q)
		if !v.Range.Start.Equal(v.Range.End) || len(v.Intervals)+len(v.Evidence)+len(v.Operations) != 0 {
			t.Errorf("%+v: %+v", q, v)
		}
		if v.Part != nil && v.Part.Totals[workshop.DistanceM].Value != 0 {
			t.Errorf("%+v: totals %+v", q, v.Part.Totals)
		}
		q.From, q.Through, q.SecondFrom, q.SecondThrough = "2011-12-31", "2011-12-31", "2011-12-30", "2011-12-30"
		if v = workshopViewRead(t, s, q); v.Part != nil && (v.Part.Totals[workshop.DistanceM].Value != 1000 || v.Part.SecondTotals[workshop.DistanceM].Value != 0) {
			t.Errorf("%+v: totals %+v %+v", q, v.Part.Totals, v.Part.SecondTotals)
		}
	}
	if v := workshopViewRead(t, s, WorkshopQuery{Part: "p", AsOf: "2011-12-30"}); !v.AsOf.Before(time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("as of %s", v.AsOf)
	}
}

// Without positions a pair is formed only where it is unambiguous.
func TestWorkshopViewExchangesWithoutPosition(t *testing.T) {
	for _, test := range []struct {
		first, second []workshop.Move
		want          int
	}{
		{[]workshop.Move{{PartID: "p", GearID: "a"}}, []workshop.Move{{PartID: "p"}, {PartID: "r", GearID: "a", Slot: "front"}}, 1},
		{[]workshop.Move{{PartID: "p", GearID: "a"}, {PartID: "wheel", GearID: "a"}}, []workshop.Move{{PartID: "p"}, {PartID: "wheel"}, {PartID: "r", GearID: "a"}}, 3},
		{[]workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}, []workshop.Move{{PartID: "p", GearID: "a", Slot: "rear"}}, 2},
	} {
		s := workshopViewFixture(t, []workshop.Change{{At: workshopViewDay(1, 1), Moves: test.first}, {At: workshopViewDay(2, 1), Moves: test.second}}, nil)
		got := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"}).Exchanges["1"]
		if len(got) != test.want || test.want == 1 && (got[0].MountedPartID != "r" || got[0].Slot != "front") {
			t.Fatalf("%+v: %+v", test.second, got)
		}
	}
}

// A correction is a request of its own but stays with the entries its first
// version was recorded with.
func TestWorkshopViewBatchOfCorrection(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a"}}}}, nil)
	fix := s.history[0]
	fix.ID, fix.RequestID, fix.Supersedes, fix.Sequence = "fix", "later", fix.ID, 2
	s.history = append(s.history, fix)
	var err error
	if s.projection, err = workshop.Replay(s.history); err != nil {
		t.Fatal(err)
	}
	v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"})
	if len(v.Batches) != 1 || v.Batches["fix"] != "request" {
		t.Fatalf("batches: %+v", v.Batches)
	}
}

// A reading stores only the ID of its series. The history names the series
// under its latest definition, also for a cancelled reading.
func TestWorkshopViewMeasurementSeries(t *testing.T) {
	s := workshopViewFixture(t, nil, nil)
	record := func(id, kind, supersedes string, day int, service *workshop.ServiceChange) {
		data, err := json.Marshal(workshop.Effects{Service: service})
		if err != nil {
			t.Fatal(err)
		}
		s.history = append(s.history, workshop.Operation{ID: id, RequestID: id, Version: 1, Sequence: int64(len(s.history) + 1),
			Kind: kind, Source: "manual", At: workshopViewDay(1, day), Target: workshopPart("p"), Data: data, Supersedes: supersedes})
	}
	series := workshop.SeriesDefinition{Name: "Tread", Key: "tread", Unit: "mm", Direction: workshop.Decreasing}
	renamed := series
	renamed.Name = "Tread depth"
	reading := &workshop.ServiceChange{Point: &workshop.ReadingValue{SeriesID: "series", Value: new(3.5)}}
	record("series", "service", "", 1, &workshop.ServiceChange{Series: &series})
	record("reading", "service", "", 2, reading)
	record("renamed", "service", "series", 1, &workshop.ServiceChange{Series: &renamed})
	check := func(section string) {
		t.Helper()
		var err error
		if s.projection, err = workshop.Replay(s.history); err != nil {
			t.Fatal(err)
		}
		v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: section})
		if len(v.MeasurementSeries) != 1 || v.MeasurementSeries["series"] != renamed {
			t.Fatalf("%s: %+v", section, v.MeasurementSeries)
		}
	}
	check("operations")
	record("undone", "cancel", "reading", 2, nil)
	check("audit")
	if v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"}); v.MeasurementSeries != nil {
		t.Fatalf("without readings: %+v", v.MeasurementSeries)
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

// The history says what an edit changed and what a cancellation took back,
// also for versions that are no longer in force.
func TestWorkshopViewNamesReplacedEntries(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{{At: workshopViewDay(1, 2), Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}}}, nil)
	add := func(id, kind string, day int, supersedes, data string) {
		s.history = append(s.history, workshop.Operation{ID: id, RequestID: id, Version: 1, Sequence: int64(len(s.history) + 1), Kind: kind, Source: "manual",
			At: workshopViewDay(1, day), Target: workshopPart("p"), Supersedes: supersedes, Data: json.RawMessage(data)})
	}
	identity := func(name string) string {
		return `{"identity":{"typeKey":"bike.tire","name":"` + name + `","condition":"new","definition":{"target":{"kind":"part","id":"p"},"typeKey":"bike.tire"}}}`
	}
	add("create", "create", 1, "", identity("Bought"))
	add("first", "edit", 3, "", identity("Typo"))
	add("fixed", "edit", 3, "first", identity("First"))
	add("second", "edit", 5, "", identity("Second"))
	add("third", "edit", 7, "", identity("Third"))
	add("cancel", "cancel", 8, "third", `{}`)
	var err error
	if s.projection, err = workshop.Replay(s.history); err != nil {
		t.Fatal(err)
	}
	want := func(section string, names map[string]string) {
		t.Helper()
		v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: section})
		got := map[string]string{}
		for id, before := range v.PriorIdentities {
			got[id] = before.Name
		}
		if !maps.Equal(got, names) {
			t.Fatalf("%s: before %v, want %v", section, got, names)
		}
		if section == "audit" && (len(v.Cancelled) != 1 || v.Cancelled["cancel"].ID != "third") {
			t.Fatalf("cancelled: %+v", v.Cancelled)
		}
	}
	want("operations", map[string]string{"fixed": "Bought", "second": "First"})
	want("audit", map[string]string{"first": "Bought", "fixed": "Bought", "third": "Second"})
}

// The correction trail names the exchange of the version in force only.
func TestWorkshopViewAuditExchanges(t *testing.T) {
	s := workshopViewFixture(t, []workshop.Change{
		{At: workshopViewDay(1, 1), Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "p", GearID: "b", Slot: "front"}}},
	}, nil)
	old := s.history[1]
	fixed := old
	fixed.ID, fixed.RequestID, fixed.Sequence, fixed.Supersedes = "fixed", "fixed", 3, old.ID
	s.history = append(s.history, fixed)
	var err error
	if s.projection, err = workshop.Replay(s.history); err != nil {
		t.Fatal(err)
	}
	v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "audit"})
	if len(v.Audit) != 2 || len(v.Exchanges) != 1 || len(v.Exchanges["fixed"]) != 2 {
		t.Fatalf("exchanges %+v", v.Exchanges)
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

func TestWorkshopViewResolvesConvertedAndMergedPart(t *testing.T) {
	s := workshopViewFixture(t, nil, nil)
	s.projection.Redirects = map[string]string{"old": "merged"}
	s.projection.Merges = map[workshop.Target]workshop.Target{workshopPart("merged"): workshopPart("p")}
	v := workshopViewRead(t, s, WorkshopQuery{Gear: "old"})
	if v.RedirectedFrom != "old" || v.Part == nil || v.Part.Target != workshopPart("p") {
		t.Fatal(v.RedirectedFrom, v.Part)
	}
}

func TestWorkshopViewUndatedStoredAssembly(t *testing.T) {
	start, end := workshopViewDay(1, 1), workshopViewDay(4, 1)
	baseline := workshop.Change{ID: "original", At: start, Moves: []workshop.Move{{PartID: "p", ParentID: "wheel", Slot: "tire"}}}
	s := workshopViewFixture(t, []workshop.Change{baseline,
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "front"}}},
		{At: workshopViewDay(3, 1), Moves: []workshop.Move{{PartID: "wheel"}}},
		{At: end, Moves: []workshop.Move{{PartID: "p"}, {PartID: "r", ParentID: "wheel", Slot: "tire"}}},
	}, []workshop.Assignment{workshopViewUse("a", "ride", workshopViewDay(2, 5), 20000, 0)})
	s.projection.Legacy = &workshop.Takeover{At: start, Baseline: []workshop.Change{baseline}}
	v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"})
	if len(v.Exchanges["3"]) != 1 {
		t.Fatalf("exchanges: %+v", v.Exchanges)
	}
	e := v.Exchanges["3"][0]
	c := e.RemovedTotals[workshop.DistanceM]
	if !e.RemovedSinceUnknown || e.GearID != "" || c.Value != 20000 || c.Certainty != workshop.CertaintyMinimum {
		t.Fatalf("stored assembly: %+v", e)
	}
	impact := WorkshopMountImpact{Before: WorkshopMountChanges{Direct: []workshop.DirectSpan{{PartID: "p", ParentID: "wheel", Slot: "tire", Start: start}}}}
	got, err := s.reviewRemovals(impact, s.projection, end)
	if err != nil || len(got) != 1 || !got[0].SinceUnknown || !got[0].AtLeast || got[0].DistanceM != c.Value {
		t.Fatalf("approval: %+v %v", got, err)
	}
}

func TestWorkshopViewUndatedMountTotals(t *testing.T) {
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	baseline := workshop.Change{ID: "original", At: start, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "chain"}}}
	s := workshopViewFixture(t, []workshop.Change{baseline,
		{At: workshopViewDay(2, 1), Moves: []workshop.Move{{PartID: "p"}, {PartID: "r", GearID: "a", Slot: "chain"}}},
	}, []workshop.Assignment{workshopViewUse("a", "ride", workshopViewDay(1, 5), 20000, 0)})
	s.projection.Legacy = &workshop.Takeover{At: start, Baseline: []workshop.Change{baseline}}
	check := func(name string, totals WorkshopTotals, want workshop.Certainty) {
		t.Helper()
		if c := totals[workshop.DistanceM]; c.Value != 20000 || c.Minimum != 20000 || c.Certainty != want {
			t.Errorf("%s: %+v, want %s", name, c, want)
		}
	}
	for _, from := range []string{"", "2024-12-31", "2025-01-01", "2025-01-03"} {
		want := workshop.CertaintyMinimum
		if from >= "2025-01-01" {
			want = workshop.CertaintyExact
		}
		q := WorkshopQuery{View: "history", Part: "p", Section: "intervals", From: from}
		if from != "" {
			q.Through = "2025-01-31"
		}
		v := workshopViewRead(t, s, q)
		if len(v.Intervals) != 1 {
			t.Fatalf("intervals: %+v", v.Intervals)
		}
		check("list "+from, v.Intervals[0].Totals, want)
		q.Section, q.Interval = "evidence", start.Format(time.RFC3339Nano)
		check("evidence "+from, workshopViewRead(t, s, q).IntervalTotals, want)
	}
	v := workshopViewRead(t, s, WorkshopQuery{View: "history", Section: "operations"})
	if len(v.Exchanges["1"]) != 1 || !v.Exchanges["1"][0].RemovedSinceUnknown {
		t.Fatalf("exchanges: %+v", v.Exchanges)
	}
	check("removed", v.Exchanges["1"][0].RemovedTotals, workshop.CertaintyMinimum)
}
