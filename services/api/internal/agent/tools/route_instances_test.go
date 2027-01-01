package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// routeInstance is one of several servers that share only the database.
type routeInstance struct {
	*Gateway
	t    *testing.T
	user string
}

func newRouteInstance(t *testing.T, mode dbaccount.Mode, user, router string) routeInstance {
	t.Helper()
	pool, accounts := strict.OpenProbe(t, mode, nil)
	db := &database.DB{Pool: pool, Accounts: accounts}
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	segments := t.TempDir()
	if err := os.WriteFile(filepath.Join(segments, "E10_N45.rd5"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	RegisterAll(reg)
	confirm := agent.NewConfirmationManagerWithPool(pool, time.Minute)
	t.Cleanup(confirm.Close)
	return routeInstance{t: t, user: user, Gateway: NewGateway(reg, &Deps{
		DB: db, Readonly: db.ReadonlyPool, Audit: agent.NewAuditWriter(db), Confirm: confirm,
		Access: grantedAccess("save_planned_route"), BRouterURL: router, BRouterSegmentsDir: segments,
		BRouterProfilesDir: directProfilesDir(t, "hiking-mountain"),
	})}
}

func (i routeInstance) read(tool, args string) (map[string]any, error) {
	out, err := i.Read(i.t.Context(), ReadRequest{Access: agent.Assistant(), UserID: i.user, SessionID: uuid.NewString(), ToolCallID: "read", ToolName: tool, Args: json.RawMessage(args)})
	raw, _ := json.Marshal(out.Result.Result)
	var result map[string]any
	_ = json.Unmarshal(raw, &result)
	return result, err
}

// saving is a save that was prepared and confirmed.
type saving struct{ action string }

func (i routeInstance) prepareSave(on routeInstance, args json.RawMessage) (saving, error) {
	i.t.Helper()
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: i.user, SessionID: uuid.NewString(), ToolCallID: "save", ToolName: "save_planned_route", Args: args}
	prepared, err := i.PrepareAction(i.t.Context(), req)
	if err != nil {
		return saving{}, err
	}
	if !on.Deps.Confirm.ResolveForUser(dbaccount.As(i.t.Context(), i.user), i.user, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		i.t.Fatal("confirmation not found on the other instance")
	}
	return saving{prepared.ActionID}, nil
}

func (i routeInstance) save(s saving) error {
	_, err := i.ExecuteConfirmedAction(i.t.Context(), s.action, i.user)
	return err
}

// A place found on one server leads to a route on another one, which a third
// one saves, once.
func TestRouteAcrossInstances(t *testing.T) {
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"LineString","coordinates":[[11.1,48.1,500],[11.15,48.15,530],[11.2,48.2,510]]},"properties":{"track-length":"13400","filtered ascend":"28"}}]}`))
	}))
	defer router.Close()
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			owner, user := executionEnvelopeTestDB(t)
			insertRouteLocationTag(t, owner.Pool, user, "Synthetic Depot", "standort", 48.1, 11.1)
			mustExec(t, owner, `INSERT INTO osm_pois (osm_id, osm_type, name, category, type, tags, geom)
				VALUES (-990107, 'N', 'Synthetic Spring', 'natural', 'spring', '{}', ST_SetSRID(ST_MakePoint(11.15, 48.15), 4326))`)
			t.Cleanup(func() {
				_, _ = owner.Pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = -990107`)
			})
			a, b, c := newRouteInstance(t, mode, user, router.URL), newRouteInstance(t, mode, user, router.URL), newRouteInstance(t, mode, user, router.URL)
			count := func(sql string) (n int) {
				t.Helper()
				if err := owner.Pool.QueryRow(t.Context(), sql, user).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			routes := func() int { return count(`SELECT count(*) FROM planned_routes WHERE user_id = $1`) }
			previews := func() int {
				return count(`SELECT count(*) FROM agent_route_references WHERE user_id = $1 AND kind = 'preview'`)
			}

			found, err := a.read("resolve_user_location", `{"query":"Synthetic Depot"}`)
			if err != nil {
				t.Fatal(err)
			}
			ref := stringValue(found["candidates"].([]any)[0].(map[string]any)["ref"])
			plan := func(on routeInstance) json.RawMessage {
				t.Helper()
				route, err := on.read("plan_route_between", `{"from":{"ref":"`+ref+`"},"via":[{"lat":48.15,"lng":11.15}],"to":{"lat":48.2,"lng":11.2},"profile_key":"hiking-mountain"}`)
				if err != nil || route["route_preview_token"] == nil {
					t.Fatalf("route = %v, %v", route, err)
				}
				args, _ := json.Marshal(map[string]any{"preview_token": route["route_preview_token"], "name": "Synthetic Round", "sport_type": "hiking"})
				return args
			}
			// Places along the route are found from any server, as often as
			// wanted. The line stays where it is.
			args := plan(b)
			var saved savePlannedRouteArgs
			if err := json.Unmarshal(args, &saved); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				along, err := c.read("search_pois_on_route", `{"preview_token":"`+saved.PreviewToken+`","buffer_m":100}`)
				raw, _ := json.Marshal(along)
				if err != nil || along["count"] != 1.0 || !strings.Contains(string(raw), "Synthetic Spring") || strings.Contains(string(raw), "LineString") {
					t.Fatalf("places along the route = %s, %v", raw, err)
				}
			}
			first, err := c.prepareSave(a, args)
			if err != nil {
				t.Fatal(err)
			}
			second, err := a.prepareSave(b, args)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.save(first); err != nil {
				t.Fatal(err)
			}
			checkSavedRoute(t, owner, user)
			if routes() != 1 || previews() != 0 {
				t.Fatalf("after saving: %d routes, %d previews", routes(), previews())
			}
			if _, err := a.read("search_pois_on_route", `{"preview_token":"`+saved.PreviewToken+`"}`); !errors.Is(err, agent.ErrRoutePreviewGone) {
				t.Errorf("places along a saved preview: %v", err)
			}
			// The repeated action only tells its result.
			if err := c.save(first); err != nil {
				t.Errorf("repeated action: %v", err)
			}
			// A second action for the same preview creates nothing.
			if err := c.save(second); !errors.Is(err, agent.ErrRoutePreviewGone) {
				t.Errorf("second action: %v", err)
			}
			if _, err := a.prepareSave(b, args); !errors.Is(err, agent.ErrRoutePreviewGone) {
				t.Errorf("new action: %v", err)
			}
			if routes() != 1 {
				t.Errorf("%d routes, want one", routes())
			}

			// Two servers save the same preview at the same time.
			args = plan(c)
			first, err = a.prepareSave(b, args)
			if err != nil {
				t.Fatal(err)
			}
			second, err = b.prepareSave(c, args)
			if err != nil {
				t.Fatal(err)
			}
			other := make(chan error, 1)
			go func() { other <- c.save(first) }()
			mine, theirs := a.save(second), <-other
			if (mine == nil) == (theirs == nil) || !errors.Is(errors.Join(mine, theirs), agent.ErrRoutePreviewGone) {
				t.Errorf("at the same time: %v and %v", mine, theirs)
			}
			if routes() != 2 || previews() != 0 {
				t.Errorf("after two savings: %d routes, %d previews", routes(), previews())
			}

			// A route that cannot be created, and one whose action cannot be
			// completed, leave the preview for another try.
			args = plan(a)
			for step, sql := range map[string][2]string{
				"refused route": {
					`ALTER TABLE planned_routes ADD CONSTRAINT synthetic_refusal CHECK (name <> 'Synthetic Round') NOT VALID`,
					`ALTER TABLE planned_routes DROP CONSTRAINT synthetic_refusal`,
				},
				"incomplete action": {
					`ALTER TABLE agent_audit_log ADD CONSTRAINT synthetic_refusal CHECK (result_status <> 'executed') NOT VALID`,
					`ALTER TABLE agent_audit_log DROP CONSTRAINT synthetic_refusal`,
				},
			} {
				first, err = b.prepareSave(c, args)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := owner.Pool.Exec(t.Context(), sql[0]); err != nil {
					t.Fatal(err)
				}
				err = a.save(first)
				if _, dropErr := owner.Pool.Exec(t.Context(), sql[1]); dropErr != nil {
					t.Fatal(dropErr)
				}
				if err == nil || routes() != 2 || previews() != 1 {
					t.Fatalf("%s: %v, %d routes, %d previews", step, err, routes(), previews())
				}
			}
			first, err = c.prepareSave(a, args)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.save(first); err != nil || routes() != 3 || previews() != 0 {
				t.Fatalf("second try: %v, %d routes, %d previews", err, routes(), previews())
			}

			// While another process is stuck, places are still shown.
			stuck, err := owner.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stuck.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := stuck.Exec(t.Context(), `SELECT pg_advisory_xact_lock($1)`, database.LockRoutePlaceReferences); err != nil {
				t.Fatal(err)
			}
			found, err = b.read("resolve_user_location", `{"query":"Synthetic Depot"}`)
			if err != nil || found["count"] != 1.0 || found["refs_unavailable"] != true {
				t.Fatalf("places without references: %v, %v", found, err)
			}
		})
	}
}

// checkSavedRoute reads the only route again: it is the one that was shown.
func checkSavedRoute(t *testing.T, db *database.DB, user string) {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id FROM planned_routes WHERE user_id = $1`, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	route, err := db.GetRoute(t.Context(), id, user)
	if err != nil {
		t.Fatal(err)
	}
	if route.Name != "Synthetic Round" || route.SportType != "hiking" || route.Profile != "hiking-mountain" || route.RoutingEngine == nil || *route.RoutingEngine != "brouter" ||
		route.EstimatedTimeMin != nil || route.Difficulty != nil || route.GeometryGeoJSON != `{"type":"LineString","coordinates":[[11.1,48.1],[11.15,48.15],[11.2,48.2]]}` {
		t.Errorf("route = %+v", route)
	}
	// The total is the end of the profile, the segments keep the length along
	// the ways.
	var profile []profileSample
	if err := json.Unmarshal(route.ElevationProfile, &profile); err != nil || len(profile) != 3 || profile[2].DistM != *route.TotalDistanceM || route.RouteSchemaVersion != 1 {
		t.Errorf("profile = %s, format %d, %v", route.ElevationProfile, route.RouteSchemaVersion, err)
	}
	if math.Abs(*route.TotalDistanceM-13367.5) > 1 || *route.TotalElevationGain != 28 || *route.TotalElevationLoss != 18 || len(route.Waypoints) != 3 || len(route.Segments) != 2 {
		t.Fatalf("totals %v, %v, %v; %d waypoints, %d segments", *route.TotalDistanceM, *route.TotalElevationGain, *route.TotalElevationLoss, len(route.Waypoints), len(route.Segments))
	}
	var distance, gain, loss float64
	for i, s := range route.Segments {
		distance, gain, loss = distance+s.DistanceM, gain+s.ElevationGain, loss+s.ElevationLoss
		if s.FromWaypoint != route.Waypoints[i].ID || s.ToWaypoint != route.Waypoints[i+1].ID {
			t.Errorf("segment %d joins %s and %s", i, s.FromWaypoint, s.ToWaypoint)
		}
	}
	if math.Abs(distance-13400)+math.Abs(gain-28)+math.Abs(loss-18) > 1e-6 || route.Segments[0].ElevationLoss != 0 {
		t.Errorf("segments add up to %v, %v, %v", distance, gain, loss)
	}
}

// Between the confirmation and the write a right can be taken back, the
// preview can run out or be replaced, or the whole account can go. None of it
// creates a route, and a missing right uses up no preview.
func TestSaveRouteAfterThingsChanged(t *testing.T) {
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(serviceLine(`[[11.1,48.1,500],[11.2,48.2,510]]`, `{"track-length":"13400"}`)))
	}))
	defer router.Close()
	for name, tc := range map[string]struct {
		change   func(t *testing.T, owner *database.DB, access *changingAccess, user, token string)
		previews int
		check    func(error) bool
	}{
		"right to planning taken back": {func(_ *testing.T, _ *database.DB, access *changingAccess, _, _ string) {
			access.revoke(agent.ScopePlanning)
		}, 1, isAccessDenied},
		"right to routes taken back": {func(_ *testing.T, _ *database.DB, access *changingAccess, _, _ string) {
			access.revoke(agent.ScopeRoutes)
		}, 1, isAccessDenied},
		"preview ran out": {func(t *testing.T, owner *database.DB, _ *changingAccess, _, token string) {
			mustExec(t, owner, `UPDATE agent_route_references SET issued_at = now() - interval '31 minutes', expires_at = now() - interval '1 minute' WHERE id = $1`, token)
		}, 1, isPreviewGone},
		"preview was displaced": {func(t *testing.T, owner *database.DB, _ *changingAccess, _, token string) {
			mustExec(t, owner, `DELETE FROM agent_route_references WHERE id = $1`, token)
		}, 0, isPreviewGone},
		"account is being deleted": {func(t *testing.T, owner *database.DB, _ *changingAccess, user, _ string) {
			mustExec(t, owner, `UPDATE users SET deleted_at = now() WHERE id = $1`, user)
		}, 1, func(err error) bool { return err != nil && strings.Contains(err.Error(), "account is not active") }},
	} {
		t.Run(name, func(t *testing.T) {
			owner, user := executionEnvelopeTestDB(t)
			access := &changingAccess{settings: defaultSettings("save_planned_route")}
			instance := newRouteInstance(t, dbaccount.Strict, user, router.URL)
			instance.Deps.Access = access.load
			route, err := instance.read("plan_route", `{"waypoints":[[11.1,48.1],[11.2,48.2]],"profile":"hiking-mountain"}`)
			token := stringValue(route["route_preview_token"])
			if err != nil || token == "" {
				t.Fatalf("route = %v, %v", route, err)
			}
			confirmed, err := instance.prepareSave(instance, json.RawMessage(`{"preview_token":"`+token+`","name":"Synthetic Round","sport_type":"hiking"}`))
			if err != nil {
				t.Fatal(err)
			}
			tc.change(t, owner, access, user, token)
			if err := instance.save(confirmed); !tc.check(err) {
				t.Errorf("save: %v", err)
			}
			var routes, previews int
			var status string
			if err := owner.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM planned_routes WHERE user_id = $1),
				(SELECT count(*) FROM agent_route_references WHERE user_id = $1 AND kind = 'preview'),
				(SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND tool_name = 'save_planned_route')`, user).Scan(&routes, &previews, &status); err != nil {
				t.Fatal(err)
			}
			if routes != 0 || previews != tc.previews || status != string(ActionStatusError) {
				t.Errorf("%d routes, %d previews, action %q", routes, previews, status)
			}
		})
	}
}

func isAccessDenied(err error) bool {
	_, ok := errors.AsType[*agent.AccessDeniedError](err)
	return ok
}

func isPreviewGone(err error) bool { return errors.Is(err, agent.ErrRoutePreviewGone) }

func mustExec(t *testing.T, db *database.DB, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// The same call again finds its outcome, also after the preview is used up. A
// call with the same ID and another preview is no repetition.
func TestRepeatedSaveCallFindsItsRoute(t *testing.T) {
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(serviceLine(`[[11.1,48.1,500],[11.2,48.2,510]]`, `{"track-length":"13400"}`)))
	}))
	defer router.Close()
	_, user := executionEnvelopeTestDB(t)
	a, b := newRouteInstance(t, dbaccount.Strict, user, router.URL), newRouteInstance(t, dbaccount.Strict, user, router.URL)
	request := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "save", ToolName: "save_planned_route"}
	for i := range 2 {
		route, err := a.read("plan_route", `{"waypoints":[[11.1,48.1],[11.2,48.2]],"profile":"hiking-mountain"}`)
		if err != nil {
			t.Fatal(err)
		}
		request.Args = json.RawMessage(`{"preview_token":"` + stringValue(route["route_preview_token"]) + `","name":"Synthetic Round","sport_type":"hiking"}`)
		if i > 0 {
			break
		}
		action, err := a.PrepareAction(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		if !a.Deps.Confirm.ResolveForUser(dbaccount.As(t.Context(), user), user, request.SessionID, request.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
			t.Fatal("not confirmed")
		}
		if err := a.save(saving{action.ActionID}); err != nil {
			t.Fatal(err)
		}
		again, err := b.PrepareAction(t.Context(), request)
		if err != nil || again.ActionID != action.ActionID || again.Status != ActionStatusExecuted {
			t.Fatalf("repeated call: %+v, %v", again, err)
		}
	}
	if _, err := b.PrepareAction(t.Context(), request); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("same call with another preview: %v", err)
	}
}
