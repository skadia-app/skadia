package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkshopConvertLegacyEquipmentAndFollowOrigin(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	source := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,brand,notes) VALUES($1,$2,'Chain','bike.chain','bike','Maker','Used')`, source, owner); err != nil {
		t.Fatal(err)
	}
	read := func(gear string) WorkshopView {
		t.Helper()
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Gear: gear})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	submit := func(changes ...WorkshopChange) WorkshopResult {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: read("").Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	submit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	// An effort keeps the gear it was ridden with. It cannot keep gear that
	// is no longer equipment.
	var effort string
	if err := db.Pool.QueryRow(ctx, `WITH a AS (INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now()-interval '2 days','cycling') RETURNING id),
 s AS (INSERT INTO segments(created_by,name,sport_group,segment_type) VALUES($1,'Synthetic','cycling','standard') RETURNING id),
 v AS (INSERT INTO segment_versions(segment_id,version_number,track,valid_from,created_by)
  SELECT id,1,ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)',4326),CURRENT_DATE,$1 FROM s RETURNING id,segment_id)
 INSERT INTO segment_efforts(segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s,sport_type,sub_type,gear_id,superseded_at)
 SELECT v.segment_id,v.id,a.id,$1,now(),60,'cycling','generic',$2,now() FROM a,v RETURNING id::text`, owner, source).Scan(&effort); err != nil {
		t.Fatal(err)
	}
	seed, _ := json.Marshal(map[string]string{"sourceGearId": source})
	results := submit(WorkshopChange{Kind: "create", At: at, Target: WorkshopRef{Kind: "part", LocalRef: "p"}, Data: seed}, WorkshopChange{Kind: "conversion", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", ID: source}, Data: json.RawMessage(`{"conversion":{"action":"convert","partId":"p"}}`)})
	part := results.References["p"]
	v := read("")
	if len(v.Items) != 1 || v.Items[0].Target != part || v.Items[0].Brand != "Maker" {
		t.Fatalf("duplicate or lost identity: %+v", v.Items)
	}
	redirect := read(source)
	if redirect.Part == nil || redirect.Part.Target != part || redirect.Part.Identity.Notes != "Used" {
		t.Fatalf("missing redirect: %+v", redirect.Part)
	}
	var released bool
	if err := db.Pool.QueryRow(ctx, `SELECT gear_id IS NULL FROM segment_efforts WHERE id=$1`, effort).Scan(&released); err != nil || !released {
		t.Fatalf("segment effort still names the converted gear: %v", err)
	}
}
