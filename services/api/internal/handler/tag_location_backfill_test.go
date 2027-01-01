package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type locationWeatherCalls chan enrichment.WeatherRequest

func (calls locationWeatherCalls) FetchReadings(_ context.Context, reqs []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	r := reqs[0]
	calls <- r
	if r.At.UTC().Hour() == 10 {
		return nil, errors.New("weather unavailable")
	}
	return []model.WeatherReading{{ReadingType: "single", RecordedAt: r.At, TempC: new(12.0)}}, nil
}

type accountWeatherCalls struct {
	calls     locationWeatherCalls
	db        *database.DB
	owner     string
	cancelled <-chan struct{}
}

func (w accountWeatherCalls) FetchReadings(ctx context.Context, reqs []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	select {
	case <-w.cancelled:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var role, db, owner string
	if err := w.db.Pool.QueryRow(ctx, `SELECT current_user,current_database(),current_setting('app.current_user_id')`).Scan(&role, &db, &owner); err != nil {
		return nil, err
	}
	if owner != w.owner || role != dbrole.ForDatabase("skadia_account", db) {
		return nil, errors.New("unexpected backfill account")
	}
	return w.calls.FetchReadings(ctx, reqs)
}

func strictLocationHandler(t *testing.T, user string, calls locationWeatherCalls, request context.Context) *Handler {
	t.Helper()
	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	return &Handler{DB: db, Stage1Deps: &enrichment.Stage1Deps{Weather: accountWeatherCalls{calls, db, user, request.Done()}}}
}

func TestTagLocationRefreshFromAppAndChat(t *testing.T) {
	ctx := t.Context()
	pool := backfillTestPool(t)
	user := backfillTestUser(t, pool)
	calls := make(locationWeatherCalls, 8)
	h := &Handler{DB: &database.DB{Pool: pool}, Stage1Deps: &enrichment.Stage1Deps{Weather: calls}}
	tag := uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO tags(id,user_id,name,lat,lng) VALUES ($1,$2,'Studio',20,10)", tag, user)
	ids := []string{uuid.NewString(), uuid.NewString()}
	slices.Sort(ids)
	// The first weather request fails. The next recording has no end.
	exec(`INSERT INTO activities(id,user_id,sport_type,started_at,ended_at,has_gps,is_virtual) VALUES
 ($1,$3,'cycling','2025-01-01 10:00Z','2025-01-01 10:30Z',false,false),
 ($2,$3,'cycling','2025-01-01 11:00Z',NULL,false,false)`, ids[0], ids[1], user)
	exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES ($1,$3),($2,$3)", ids[0], ids[1], tag)
	for _, source := range []string{"app", "chat"} {
		t.Run(source, func(t *testing.T) {
			if source == "app" {
				if w := callUpdateTag(t, h, user, tag, map[string]any{"lat": 20, "lng": 10}); w.Code != http.StatusOK {
					t.Fatal(w.Code)
				}
			} else {
				chatCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				result := changeLocationInChat(t, chatCtx, strictLocationHandler(t, user, calls, chatCtx), user, tag)
				cancel()
				if result["status"] != "ok" || len(result) != 3 {
					t.Fatalf("unexpected result: %v", result)
				}
			}
			for _, hour := range []int{10, 11} {
				select {
				case req := <-calls:
					if req.At.UTC().Hour() != hour || req.Lat != 20 || req.Lng != 10 {
						t.Fatal("unexpected weather request")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("location refresh did not continue")
				}
			}
			// The weather request happens under the post-processing lock.
			// Wait for that recording to finish before checking the result.
			unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, ids[1])
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			for i, id := range ids {
				var light, blocked, reading bool
				if err := pool.QueryRow(ctx, `SELECT sunrise_at IS NOT NULL, 'weather'=ANY(rule_unavailable_sources),
      EXISTS(SELECT FROM activity_weather WHERE activity_id=$1) FROM activities WHERE id=$1`, id).Scan(&light, &blocked, &reading); err != nil {
					t.Fatal(err)
				}
				if light != (i == 0) || blocked != (i == 0) || reading != (i == 1) {
					t.Fatalf("recording %d: light=%t blocked=%t weather=%t", i, light, blocked, reading)
				}
			}
		})
	}
}

func changeLocationInChat(t *testing.T, ctx context.Context, h *Handler, user, tag string) map[string]any {
	t.Helper()
	reg := tools.NewRegistry()
	reg.Register(tools.UpdateTagTool())
	settings := agent.DefaultAccessSettings()
	settings.WriteEnabled = true
	settings.AllowedWriteTools = []string{"update_tag"}
	confirm := agent.NewConfirmationManager(time.Minute)
	defer confirm.Close()
	gateway := tools.NewGateway(reg, &tools.Deps{
		DB: h.DB, Readonly: h.DB.ReadonlyPool, Confirm: confirm, Audit: agent.NewAuditWriter(h.DB), StartTagLocationBackfill: h.StartTagLocationBackfill,
		Access: func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil },
	})
	req := tools.ConfirmableActionRequest{Caller: tools.CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "location", ToolName: "update_tag", Args: json.RawMessage(`{"tag_id":"` + tag + `","fields":{"lat":20,"lng":10}}`)}
	p, err := gateway.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Impact.RequireManualConfirm || !confirm.ResolveForUser(ctx, user, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true}) {
		t.Fatal("manual confirmation missing")
	}
	result, err := gateway.ExecuteConfirmedAction(ctx, p.ActionID, user)
	if err != nil {
		t.Fatal(err)
	}
	return result.(map[string]any)
}

func TestTagLocationRefreshEligibility(t *testing.T) {
	ctx := t.Context()
	pool := backfillTestPool(t)
	user := backfillTestUser(t, pool)
	probe := &locationWeatherProbe{}
	h := &Handler{DB: &database.DB{Pool: pool}, Stage1Deps: &enrichment.Stage1Deps{Weather: probe}}
	tag, parent, id := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO tags(id,user_id,name,lat,lng) VALUES ($1,$2,'Studio',20,10)", tag, user)
	exec(`INSERT INTO activities(id,user_id,sport_type,started_at,has_gps,is_virtual,import_pending_hash,parent_id) VALUES
 ($1,$3,'cycling',now(),false,false,'pending',NULL),
 ($2,$3,'cycling',now(),false,false,NULL,$1)`, parent, id, user)
	exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES ($1,$2)", id, tag)
	run := func() error { return h.runLocationBackfill(ctx, user, tag, nil, true, nil) }
	skip := func() {
		t.Helper()
		if err := run(); err != nil || probe.calls != 0 {
			t.Fatalf("ineligible recording: calls=%d, err=%v", probe.calls, err)
		}
	}
	skip()
	exec("UPDATE activities SET import_pending_hash=NULL WHERE id=$1", parent)
	for _, coords := range [][2]float64{{0, 0}, {91, 1}, {1, -181}} {
		if _, err := h.DB.UpdateTag(ctx, tag, user, "", "", "", nil, nil, nil, nil, nil, &coords[0], &coords[1], true); err != nil {
			t.Fatal(err)
		}
		var stored bool
		if err := pool.QueryRow(ctx, "SELECT lat=$2 AND lng=$3 FROM tags WHERE id=$1", tag, coords[0], coords[1]).Scan(&stored); err != nil || !stored {
			t.Fatal("coordinates not stored")
		}
		skip()
	}
	exec("UPDATE tags SET lat=20,lng=10 WHERE id=$1", tag)
	exec("INSERT INTO user_enrichment_settings(user_id,enable_weather_enrichment) VALUES ($1,false) ON CONFLICT (user_id) DO UPDATE SET enable_weather_enrichment=false", user)
	if err := run(); err == nil || !strings.Contains(err.Error(), "weather enrichment disabled") || probe.calls != 0 {
		t.Fatalf("disabled: calls=%d, err=%v", probe.calls, err)
	}
	var unavailable bool
	if err := pool.QueryRow(ctx, "SELECT 'weather'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1", id).Scan(&unavailable); err != nil || !unavailable {
		t.Fatal("disabled weather not marked unavailable")
	}
	exec("UPDATE user_enrichment_settings SET enable_weather_enrichment=true WHERE user_id=$1", user)
	if err := run(); err != nil || probe.calls != 1 {
		t.Fatalf("enabled: calls=%d, err=%v", probe.calls, err)
	}
}

func TestAssignmentLocationAfterPreview(t *testing.T) {
	ctx := t.Context()
	pool := backfillTestPool(t)
	user := backfillTestUser(t, pool)
	calls := make(locationWeatherCalls, 4)
	h := &Handler{DB: &database.DB{Pool: pool}, Stage1Deps: &enrichment.Stage1Deps{Weather: calls}}
	tag := uuid.NewString()
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	slices.Sort(ids)
	if _, err := pool.Exec(ctx, "INSERT INTO tags(id,user_id,name) VALUES($1,$2,'Studio')", tag, user); err != nil {
		t.Fatal(err)
	}
	// In processing order: available, unavailable and missing weather.
	for i, id := range ids {
		at := time.Date(2025, 1, 1, 11+i, 0, 0, 0, time.UTC)
		if _, err := pool.Exec(ctx, `INSERT INTO activities(id,user_id,sport_type,started_at,has_gps,is_virtual)
 VALUES ($1,$2,'cycling',$3,false,false)`, id, user, at); err != nil {
			t.Fatal(err)
		}
		if i != 2 {
			if err := h.DB.InsertWeatherReadings(ctx, id, []model.WeatherReading{{ReadingType: "single", RecordedAt: at, TempC: new(3.0)}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, user, ids[1], true, "weather"); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.BulkTagActivitiesTool())
	reg.Register(tools.PreviewActivitySelectionTool())
	ctx = dbaccount.As(ctx, user)
	chat, cancel := context.WithCancel(ctx)
	defer cancel()
	h = strictLocationHandler(t, user, calls, chat)
	settings := agent.DefaultAccessSettings()
	settings.WriteEnabled = true
	settings.AllowedWriteTools = []string{"bulk_tag_activities"}
	confirm := agent.NewConfirmationManager(time.Minute)
	defer confirm.Close()
	gateway := tools.NewGateway(reg, &tools.Deps{
		DB: h.DB, Readonly: h.DB.ReadonlyPool, Confirm: confirm, Audit: agent.NewAuditWriter(h.DB), ActivitySync: h.NewActivityReconciler(),
		Access: func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil },
	})
	req := tools.ConfirmableActionRequest{Caller: tools.CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "assign", ToolName: "bulk_tag_activities"}
	preview, err := gateway.Read(ctx, tools.ReadRequest{Access: agent.Assistant(), UserID: user, SessionID: req.SessionID,
		ToolCallID: "preview", ToolName: "preview_activity_selection", Args: json.RawMessage(`{"all_history":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	selection, _ := preview.Result.Result.(map[string]any)
	req.Args, _ = json.Marshal(map[string]any{"selection_ref": selection["selection_ref"], "tag_name": "Studio", "mode": "add"})
	p, err := gateway.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.SummaryParams["action"] != "add" || p.SummaryParams["affected"] != 3 {
		t.Fatal(p.SummaryParams)
	}
	if _, err := pool.Exec(ctx, "UPDATE tags SET lat=20,lng=10 WHERE id=$1", tag); err != nil {
		t.Fatal(err)
	}
	if !confirm.ResolveForUser(ctx, user, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true}) {
		t.Fatal("missing confirmation")
	}
	_, err = gateway.ExecuteConfirmedAction(chat, p.ActionID, user)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	for _, hour := range []int{12, 13} {
		select {
		case got := <-calls:
			if got.At.UTC().Hour() != hour {
				t.Fatalf("request for %v, want hour %d", got.At, hour)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing weather request")
		}
	}
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, ids[2])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for i, id := range ids {
		readings, err := h.DB.GetWeatherReadings(ctx, id)
		want := 12.0
		if i == 0 {
			want = 3
		}
		if err != nil || len(readings) != 1 || readings[0].TempC == nil || *readings[0].TempC != want {
			t.Fatalf("recording %d: weather mismatch %v", i, err)
		}
	}
}
