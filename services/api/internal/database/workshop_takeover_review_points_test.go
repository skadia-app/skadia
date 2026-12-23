package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// The takeover puts an undated part price and a receipt amount under review.
// Each point ends once the user supplies what it asks for: dating the
// booking ends the one, deleting the receipt the other. The other point
// stays until then.
func TestWorkshopTakeoverCostReviewPointsEnd(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	var part, receipt string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,type_key,status,installed_at,purchase_price,attributes)
 VALUES($1,$2,'Cassette 1','bike.cassette','bike.cassette','active',now()-interval '60 days',139.00,'{}'::jsonb) RETURNING id`, f.owner, f.gear).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,document_amount,document_currency,document_date)
 VALUES($1,$2,'receipt','example.pdf','application/pdf',123,89.00,'EUR',current_date-50) RETURNING id`, f.owner, f.gear).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	open := func() (dated, reviewed bool, revision string) {
		t.Helper()
		v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		has := func(code, id string) bool {
			return slices.ContainsFunc(v.LegacyConflicts, func(c workshop.LegacyConflict) bool { return c.Code == code && c.Record.ID == id })
		}
		if v.Counts.LegacyConflicts != len(v.LegacyConflicts) {
			t.Fatalf("count %d for %+v", v.Counts.LegacyConflicts, v.LegacyConflicts)
		}
		return has("cost_date", part), has("cost_review", receipt), v.Revision
	}
	dated, reviewed, revision := open()
	if !dated || !reviewed {
		t.Fatalf("review points after the takeover: date %v receipt %v", dated, reviewed)
	}

	ref := workshop.LegacyReference{Kind: "gear_components", ID: part}
	data, err := json.Marshal(map[string]workshop.CostChange{"cost": {Posting: &workshop.CostEntry{Kind: workshop.CostPurchase, State: workshop.CostBooked,
		PayerGearID: f.gear, Amount: "139", Currency: "EUR", Legacy: &ref}}})
	if err != nil {
		t.Fatal(err)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []WorkshopChange{
		{Kind: "cost", At: time.Now().UTC().AddDate(0, 0, -70), Target: WorkshopRef{Kind: "part", ID: part}, Data: data},
	}}
	preview, err := db.PreviewWorkshop(ctx, f.owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, r); err != nil {
		t.Fatalf("date the booking: %v %+v", err, preview.Issues)
	}
	if dated, reviewed, _ = open(); dated || !reviewed {
		t.Fatalf("after dating the booking: date %v receipt %v", dated, reviewed)
	}

	f.exec(t, `DELETE FROM gear_documents WHERE id=$1`, receipt)
	if dated, reviewed, _ = open(); dated || reviewed {
		t.Fatalf("after deleting the receipt: date %v receipt %v", dated, reviewed)
	}
}

// Before the takeover the status, the place and the swaps of a part changed
// independently. What contradicts each other then does not keep the account
// from its takeover: it is under review until the user states the place or
// since when the status applies.
func TestWorkshopTakeoverContradictoryPartsUnderReview(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	day := func(n int) time.Time { return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, n) }
	part := func(t *testing.T, f takeoverFixture, typ, status string, parent any) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,status,installed_at,attributes)
 VALUES($1,$2,$3,$4,$4,$4,$5,$6,'{}'::jsonb) RETURNING id`, f.owner, f.gear, parent, typ, status, day(-60)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `INSERT INTO component_assignments(component_id,gear_id,installed_at) VALUES($1,$2,$3)`, id, f.gear, day(-60))
		return id
	}
	mounting := func(t *testing.T, f takeoverFixture, id, slot string, from int, recorded, until time.Time) WorkshopChange {
		t.Helper()
		data, err := json.Marshal(map[string]any{"mounting": workshopMountingInput{Start: recorded, GearID: f.gear, Slot: slot, Until: until}})
		if err != nil {
			t.Fatal(err)
		}
		return WorkshopChange{Kind: "mounting", At: day(from), Target: workshopPartRef(id), Data: data}
	}
	// inside mounts a part in the one named as given, from now on.
	inside := func(t *testing.T, f takeoverFixture, id, parent, slot string) WorkshopChange {
		t.Helper()
		c := mounting(t, f, id, slot, 0, time.Time{}, time.Time{})
		var input map[string]workshopMountingInput
		if err := json.Unmarshal(c.Data, &input); err != nil {
			t.Fatal(err)
		}
		m := input["mounting"]
		m.GearID = ""
		if err := db.Pool.QueryRow(ctx, `SELECT id FROM gear_components WHERE user_id=$1 AND name=$2`, f.owner, parent).Scan(&m.ParentID); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{"mounting": m})
		if err != nil {
			t.Fatal(err)
		}
		c.At, c.Data = time.Now().UTC(), data
		return c
	}
	swap := func(t *testing.T, f takeoverFixture, slot, old, typ string, date *string) {
		t.Helper()
		if _, err := db.SwapGearComponent(ctx, f.owner, f.gear, slot, &old, &model.GearComponentCreate{Name: "Successor", Type: typ}, date, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// prepare returns the part under review.
		prepare func(*testing.T, takeoverFixture) string
		codes   []string
		answers func(*testing.T, takeoverFixture, string) []WorkshopChange
	}{
		{"retired wheel names an active tire", func(t *testing.T, f takeoverFixture) string {
			wheel := part(t, f, "bike.wheel", "active", nil)
			tire := part(t, f, "bike.tire", "active", wheel)
			if err := db.UpdateComponentStatus(ctx, wheel, f.owner, "retired"); err != nil {
				t.Fatal(err)
			}
			return tire
		}, []string{"parent_conflict"}, func(t *testing.T, f takeoverFixture, tire string) []WorkshopChange {
			return []WorkshopChange{mounting(t, f, tire, "tire_front", -60, day(-60), time.Time{})}
		}},
		{"swapped wheel names an active tire", func(t *testing.T, f takeoverFixture) string {
			wheel := part(t, f, "bike.wheel", "active", nil)
			tire := part(t, f, "bike.tire", "active", wheel)
			swap(t, f, "wheel_front", wheel, "bike.wheel", nil)
			return tire
		}, []string{"parent_conflict"}, func(t *testing.T, f takeoverFixture, tire string) []WorkshopChange {
			return []WorkshopChange{{Kind: "status", At: day(-1), Target: workshopPartRef(tire), Data: json.RawMessage(`{"state":"stored"}`)}}
		}},
		{"chain swapped out, moved to another bike and back", func(t *testing.T, f takeoverFixture) string {
			chain := part(t, f, "bike.chain", "active", nil)
			swap(t, f, "chain", chain, "bike.chain", new(day(-20).Format(time.DateOnly)))
			other := insertGearForUsageTest(t, db, f.owner, "Other")
			if err := db.TransferComponent(ctx, chain, f.gear, other); err != nil {
				t.Fatal(err)
			}
			if err := db.TransferComponent(ctx, chain, other, f.gear); err != nil {
				t.Fatal(err)
			}
			// The transfers happened ten and five days ago.
			f.exec(t, `UPDATE component_assignments SET installed_at=CASE WHEN installed_at<$2 THEN installed_at WHEN gear_id=$3 THEN $4 ELSE $2 END,
 removed_at=CASE WHEN removed_at IS NULL THEN NULL WHEN gear_id=$3 THEN $2 ELSE $4 END WHERE component_id=$1`, chain, day(-10), f.gear, day(-5))
			return chain
		}, []string{"mount_conflict", "status_conflict", "swap_conflict"}, func(t *testing.T, f takeoverFixture, chain string) []WorkshopChange {
			return []WorkshopChange{
				{Kind: "status", At: day(-3), Target: workshopPartRef(chain), Data: json.RawMessage(`{"state":"retired"}`)},
				mounting(t, f, chain, "chain", -60, time.Time{}, day(-20)),
				mounting(t, f, chain, "", -5, time.Time{}, day(-3)),
			}
		}},
		{"stored tire in a retired wheel", func(t *testing.T, f takeoverFixture) string {
			wheel := part(t, f, "bike.wheel", "active", nil)
			tire := part(t, f, "bike.tire", "active", wheel)
			for _, s := range []struct{ id, status string }{{tire, "stored"}, {wheel, "retired"}} {
				if err := db.UpdateComponentStatus(ctx, s.id, f.owner, s.status); err != nil {
					t.Fatal(err)
				}
			}
			return tire
		}, []string{"parent_conflict"}, func(t *testing.T, f takeoverFixture, tire string) []WorkshopChange {
			return []WorkshopChange{{Kind: "status", At: day(-1), Target: workshopPartRef(tire), Data: json.RawMessage(`{"state":"stored"}`)}}
		}},
		{"tire recorded in the sealant of its wheel", func(t *testing.T, f takeoverFixture) string {
			sealant := part(t, f, "bike.tubeless_sealant", "active", part(t, f, "bike.wheel", "active", nil))
			return part(t, f, "bike.tire", "active", sealant)
		}, []string{"parent_conflict"}, func(t *testing.T, f takeoverFixture, tire string) []WorkshopChange {
			return []WorkshopChange{inside(t, f, tire, "bike.wheel", "tire")}
		}},
		{"sealant in a retired wheel", func(t *testing.T, f takeoverFixture) string {
			wheel := part(t, f, "bike.wheel", "active", nil)
			sealant := part(t, f, "bike.tubeless_sealant", "active", wheel)
			swap(t, f, "wheel_front", wheel, "bike.wheel", new(day(-20).Format(time.DateOnly)))
			f.exec(t, `UPDATE gear_components SET installed_at=$2 WHERE id=$1`, sealant, day(-10))
			f.exec(t, `UPDATE component_assignments SET installed_at=$2 WHERE component_id=$1`, sealant, day(-10))
			return sealant
		}, []string{"parent_conflict"}, func(t *testing.T, f takeoverFixture, sealant string) []WorkshopChange {
			return []WorkshopChange{inside(t, f, sealant, "Successor", "sealant")}
		}},
		{"chain on shoes", func(t *testing.T, f takeoverFixture) string {
			f.exec(t, `UPDATE gear SET type='shoes.cycling.road', scope='shoes' WHERE id=$1`, f.gear)
			return part(t, f, "bike.chain", "active", nil)
		}, []string{workshop.LegacyUnfitPlace}, func(t *testing.T, f takeoverFixture, _ string) []WorkshopChange {
			return []WorkshopChange{{Kind: "edit", At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: f.gear},
				Data: json.RawMessage(`{"identity":{"name":"Tour","typeKey":"bike.road","condition":"used"}}`)}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTakeoverFixture(t, db)
			id := tc.prepare(t, f)
			if result, err := db.RunWorkshopTakeover(ctx, f.owner, WorkshopTakeoverOptions{}); err != nil || result.Outcome != WorkshopTakeoverActivated {
				t.Fatalf("result %+v %v", result, err)
			}
			open := func() ([]string, string) {
				t.Helper()
				v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
				if err != nil {
					t.Fatal(err)
				}
				var codes []string
				for _, c := range v.LegacyConflicts {
					// The fixture stores no totals.
					if c.Code == "balance_conflict" {
						continue
					}
					if c.Target != workshopPart(id) {
						t.Errorf("unexpected point %+v", c)
					}
					codes = append(codes, c.Code)
				}
				slices.Sort(codes)
				return codes, v.Revision
			}
			codes, revision := open()
			if !slices.Equal(codes, tc.codes) {
				t.Fatalf("points %v, want %v", codes, tc.codes)
			}
			for _, change := range tc.answers(t, f, id) {
				commitWorkshopTest(t, db, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []WorkshopChange{change}})
				codes, revision = open()
			}
			if len(codes) != 0 {
				t.Fatalf("open after the answers: %v", codes)
			}
		})
	}
}

// Two rotations share one position, so neither was taken over. Each point
// names its rotation; the user can leave one as it is, take that back, and
// ends both by setting up a rotation.
func TestWorkshopTakeoverRotationPointsEnd(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	group := func(name string) (id, part string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,type_key,status,attributes)
 VALUES($1,$2,'bike.chain','bike.chain','stored','{}'::jsonb) RETURNING id`, f.owner, "Chain "+name).Scan(&part); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `INSERT INTO chain_rotation_groups(user_id,gear_id,name,swap_interval_km) VALUES($1,$2,$3,400) RETURNING id`, f.owner, f.gear, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `INSERT INTO chain_rotation_members(group_id,component_id,position,is_active) VALUES($1,$2,1,false)`, id, part)
		return id, part
	}
	summer, chain := group("Summer")
	winter, _ := group("Winter")
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	open := func() (map[string]workshop.LegacyConflict, string) {
		t.Helper()
		v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		points := map[string]workshop.LegacyConflict{}
		for _, c := range v.LegacyConflicts {
			// Which chain is mounted is a point of its own.
			if c.Subject == workshop.LegacyRotationPoint && c.Code != "rotation_conflict" {
				points[c.Record.ID] = c
			}
		}
		return points, v.Revision
	}
	change := func(kind string, supersedes string, data map[string]any) (string, error) {
		t.Helper()
		_, revision := open()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []WorkshopChange{
			{Kind: kind, At: time.Now().UTC(), Target: WorkshopRef{Kind: "gear", ID: f.gear}, Data: raw, Supersedes: supersedes},
		}}
		preview, err := db.PreviewWorkshop(ctx, f.owner, r)
		if err != nil {
			return "", err
		}
		r.Digest = preview.Digest
		if _, err = db.CommitWorkshop(ctx, f.owner, r); err != nil {
			return "", err
		}
		return preview.Operations[0].ID, nil
	}
	dismiss := func(code string) (string, error) {
		return change("rotation", "", map[string]any{"rotation": map[string]any{"kind": "dismiss",
			"point": map[string]any{"kind": "chain_rotation_groups", "id": summer, "code": code}}})
	}

	points, _ := open()
	point := points[summer]
	if len(points) != 2 || point.Code != "rotation_position_conflict" || point.Action != workshop.LegacyActionRotation || point.Rotation == nil ||
		point.Rotation.Name != "Summer" || !slices.Equal(point.Rotation.MemberIDs, []string{chain}) || point.Rotation.Interval == nil {
		t.Fatalf("points %+v rotation %+v", points, point.Rotation)
	}
	if _, err := dismiss("rotation_order_unresolved"); err == nil {
		t.Fatal("dismissed a point nobody raised")
	}
	id, err := dismiss(point.Code)
	if err != nil {
		t.Fatal(err)
	}
	if points, _ = open(); len(points) != 1 || points[winter].Code == "" {
		t.Fatalf("after the dismissal %+v", points)
	}
	if _, err = change("cancel", id, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if points, _ = open(); len(points) != 2 {
		t.Fatalf("after taking it back %+v", points)
	}
	if _, err = change("rotation", "", map[string]any{"rotation": map[string]any{"kind": "create",
		"group": map[string]any{"position": "chain", "memberIds": []string{chain}}}}); err != nil {
		t.Fatal(err)
	}
	if points, _ = open(); len(points) != 0 {
		t.Fatalf("after setting it up %+v", points)
	}
}
