package database

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopServiceTakeover(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, part, interval, event := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	foreign := uuid.NewString()
	for _, ids := range [][4]string{{user, part, interval, event}, {uuid.NewString(), uuid.NewString(), foreign, uuid.NewString()}} {
		gear := uuid.NewString()
		exec(`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, ids[0], "test-"+ids[0][:8], ids[0]+"@example.net")
		exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES ($1,$2,'A','bike','bike')`, gear, ids[0])
		exec(`INSERT INTO gear_components(id,gear_id,name,type) VALUES ($1,$2,'A','chain')`, ids[1], gear)
		exec(`INSERT INTO gear_service_intervals(id,component_id,name,interval_type,metric_key,interval_value,last_service_distance_m)
  VALUES($1,$2,'Check','distance_m','distance_m',5000,0)`, ids[2], ids[1])
		exec(`INSERT INTO gear_service_events(id,component_id,interval_id,performed_at,notes,metric_snapshot)
  VALUES($1,$2,$3,'2026-03-10 13:15+00',$4,'{"distance_m":50000}')`, ids[3], ids[1], ids[2], ids[2])
	}
	exec(`INSERT INTO gear_service_events(component_id,performed_at,created_at) VALUES($1,'2026-03-09 13:15+00',NULL)`, part)
	doc := uuid.NewString()
	exec(`INSERT INTO gear_documents(id,user_id,service_event_id,doc_type,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,$3,'invoice','example.pdf','application/pdf',123)`, doc, user, event)
	var s workshop.LegacyServices
	load := func() error { return loadLegacyServices(ctx, tx, user, "Europe/Berlin", &s) }
	if err := load(); err != nil {
		t.Fatal(err)
	}
	if s.Zone != "Europe/Berlin" || len(s.Intervals) != 1 || len(s.Events) != 2 {
		t.Fatalf("unexpected evidence %+v", s)
	}
	v, e := s.Intervals[0], s.Events[1]
	if v.ID != interval || v.PartID != part || v.LastDistanceM == nil || *v.LastDistanceM != 0 || v.LastValue != nil || !v.LastServiceAt.IsZero() || !v.NextDueAt.IsZero() || v.Metric != workshop.DistanceM || v.Limit != 5000 {
		t.Fatalf("interval %+v", v)
	}
	if len(e.ReceiptIDs) != 1 || e.ReceiptIDs[0] != doc || e.ID != event || e.PartID != part || e.IntervalID != interval || s.Events[0].IntervalID != "" || !s.Events[0].CreatedAt.IsZero() || !json.Valid(e.MetricSnapshot) {
		t.Fatalf("events %+v", s.Events)
	}
	if err := s.Remap(func(kind, id string) (string, error) { return kind + "-" + id, nil }); err != nil {
		t.Fatal(err)
	}
	e = s.Events[1]
	if e.ReceiptIDs[0] != "gear_documents-"+doc || e.ID != "gear_service_events-"+event || e.IntervalID != "gear_service_intervals-"+interval || s.Intervals[0].ID != e.IntervalID || e.PartID != "part-"+part || e.Notes == nil || *e.Notes != interval {
		t.Fatalf("remapping %+v", s)
	}
	exec(`UPDATE gear_service_events SET interval_id=$1 WHERE id=$2`, foreign, event)
	if err := load(); err == nil {
		t.Fatal("unrelated interval accepted")
	}
}
