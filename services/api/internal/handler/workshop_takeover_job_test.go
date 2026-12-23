package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestWorkshopTakeoverJob(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	h := &Handler{DB: db, Settings: settings.NewStoreForTest(map[string]string{settings.WorkshopAutoTakeoverKey: "true"})}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	account := func() string {
		id := uuid.NewString()
		exec(`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, id, "takeover_"+id[:8], id[:8]+"@example.com")
		t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
		exec(`INSERT INTO activities (id,user_id,sport_type,started_at,distance_m,moving_time_s,elapsed_time_s,is_group_secondary,timezone)
 VALUES ($1,$2,'cycling',now()-interval '1 day',10000,1800,2000,false,'Europe/Lisbon')`, uuid.NewString(), id)
		return id
	}
	claim := func(user string) *database.LeaseJob {
		t.Helper()
		job, err := db.ClaimUserLeaseJob(ctx, "test-worker", user, []string{database.JobTypeWorkshopTakeover}, time.Minute)
		if err != nil || job == nil {
			t.Fatalf("claim: %v %v", job, err)
		}
		return job
	}
	finished := func(user, id string) *database.BackgroundJob {
		t.Helper()
		job, err := db.GetBackgroundJobByType(ctx, user, database.JobTypeWorkshopTakeover, id)
		if err != nil || job == nil {
			t.Fatalf("job: %v", err)
		}
		return job
	}
	takenOver := func(user string) bool {
		var active bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL)`, user).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return active
	}

	owner := account()
	if started, err := db.InsertWorkshopTakeoverJob(ctx, owner); err != nil || !started {
		t.Fatalf("insert: %v %v", started, err)
	}
	job := claim(owner)
	if err := h.runWorkshopTakeoverJob(ctx, job, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	done := finished(owner, job.ID)
	var meta database.WorkshopTakeoverResult
	if err := json.Unmarshal(done.Metadata, &meta); err != nil || done.Status != "completed" || meta.Outcome != database.WorkshopTakeoverActivated || !takenOver(owner) {
		t.Fatalf("job %s %s: %v", done.Status, done.Metadata, err)
	}
	var notes int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id=$1`, owner).Scan(&notes); err != nil || notes != 0 {
		t.Fatalf("notifications %d: %v", notes, err)
	}

	// A job whose parameters name another account fails without touching it.
	victim, other := account(), account()
	params, _ := json.Marshal(database.WorkshopTakeoverJobParams{UserID: victim})
	if _, started, err := db.InsertLeaseJob(ctx, other, database.JobTypeWorkshopTakeover, params); err != nil || !started {
		t.Fatalf("insert: %v %v", started, err)
	}
	job = claim(other)
	if err := h.runWorkshopTakeoverJob(ctx, job, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if done := finished(other, job.ID); done.Status != "failed" || takenOver(victim) || takenOver(other) {
		t.Fatalf("mismatched job %s", done.Status)
	}

	// Switched off by the operator: the job ends without a switch.
	if (&Handler{}).workshopAutoTakeover() {
		t.Fatal("a missing settings store must not enable automatic takeover")
	}
	h.Settings = settings.NewStoreForTest(map[string]string{settings.WorkshopAutoTakeoverKey: "false"})
	off := account()
	if _, err := db.InsertWorkshopTakeoverJob(ctx, off); err != nil {
		t.Fatal(err)
	}
	job = claim(off)
	if err := h.runWorkshopTakeoverJob(ctx, job, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	done = finished(off, job.ID)
	if err := json.Unmarshal(done.Metadata, &meta); err != nil || done.Status != "completed" || meta.Skipped != database.WorkshopTakeoverDisabled || takenOver(off) {
		t.Fatalf("switched off: %s %s: %v", done.Status, done.Metadata, err)
	}
}

func TestWorkshopAutoTakeoverSetting(t *testing.T) {
	def, ok := settings.KeysByKey[settings.WorkshopAutoTakeoverKey]
	if !ok || def.Default != "true" || def.UnavailableDefault != "false" || def.EnvVar != "WORKSHOP_AUTO_TAKEOVER" || def.Validate("maybe") == nil {
		t.Fatalf("setting %+v", def)
	}
	for value, want := range map[string]bool{"true": true, "false": false} {
		h := &Handler{Settings: settings.NewStoreForTest(map[string]string{settings.WorkshopAutoTakeoverKey: value})}
		if h.workshopAutoTakeover() != want {
			t.Fatalf("%s: want %v", value, want)
		}
	}
}

// An account with equipment waits for the background job, a new one starts
// in the workshop with its first request; switched off, both stay as they are.
func TestGetWorkshopSwitchesNewAccounts(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	account := func(sql ...string) string {
		t.Helper()
		owner := uuid.NewString()
		for _, sql := range append([]string{
			`INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1::uuid,'takeover_'||left($1::text,8),left($1::text,8)||'@example.com',true,'test')`,
			`INSERT INTO activities (id,user_id,sport_type,started_at,distance_m,moving_time_s,elapsed_time_s,is_group_secondary) VALUES (gen_random_uuid(),$1,'cycling',now()-interval '1 day',10000,1800,2000,false)`,
		}, sql...) {
			if _, err := db.Pool.Exec(ctx, sql, owner); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
		return owner
	}
	state := func(owner, value string) (string, bool) {
		t.Helper()
		h := &Handler{DB: db, Settings: settings.NewStoreForTest(map[string]string{settings.WorkshopAutoTakeoverKey: value})}
		rec := httptest.NewRecorder()
		h.GetWorkshop(rec, httptest.NewRequestWithContext(withUserAndAdmin(ctx, owner, false), http.MethodGet, "/gear/workshop", nil))
		var body struct {
			Activated bool                            `json:"activated"`
			Takeover  *database.WorkshopTakeoverState `json:"takeover"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Takeover == nil {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		return body.Takeover.State, body.Activated
	}
	equipped := account(`INSERT INTO gear (user_id,name,type,scope,sub_type) VALUES ($1,'Bike','bike','bike','road')`)
	fresh := account()
	for _, c := range []struct {
		name, owner, setting, state string
		active                      bool
	}{
		{"equipped, on", equipped, "true", database.WorkshopTakeoverStateChecking, false},
		{"equipped, off", equipped, "false", database.WorkshopTakeoverStateDisabled, false},
		{"new, off", fresh, "false", database.WorkshopTakeoverStateDisabled, false},
		{"new, on", fresh, "true", database.WorkshopTakeoverStateActivated, true},
		{"new, off again", fresh, "false", database.WorkshopTakeoverStateActivated, true},
	} {
		if got, active := state(c.owner, c.setting); got != c.state || active != c.active {
			t.Fatalf("%s: %s, active %v", c.name, got, active)
		}
	}
}
