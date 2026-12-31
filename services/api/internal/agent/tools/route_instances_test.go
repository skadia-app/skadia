package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	out, err := i.Read(i.t.Context(), ReadRequest{UserID: i.user, SessionID: uuid.NewString(), ToolCallID: "read", ToolName: tool, Args: json.RawMessage(args)})
	result, _ := out.Result.Result.(map[string]any)
	return result, err
}

// saving is a save that was prepared and confirmed.
type saving struct{ action string }

func (i routeInstance) prepareSave(on routeInstance, args json.RawMessage) (saving, error) {
	i.t.Helper()
	req := ConfirmableActionRequest{UserID: i.user, SessionID: uuid.NewString(), ToolCallID: "save", ToolName: "save_planned_route", Args: args}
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
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"LineString","coordinates":[[11.1,48.1,500],[11.2,48.2,510]]},"properties":{"track-length":"1200"}}]}`))
	}))
	defer router.Close()
	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			owner, user := executionEnvelopeTestDB(t)
			insertRouteLocationTag(t, owner.Pool, user, "Synthetic Depot", "standort", 48.1, 11.1)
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
			ref := stringValue(found["candidates"].([]map[string]any)[0]["ref"])
			plan := func(on routeInstance) json.RawMessage {
				t.Helper()
				route, err := on.read("plan_route_between", `{"from":{"ref":"`+ref+`"},"to":{"lat":48.2,"lng":11.2},"profile_key":"hiking-mountain"}`)
				if err != nil || route["route_preview_token"] == nil {
					t.Fatalf("route = %v, %v", route, err)
				}
				args, _ := json.Marshal(map[string]any{"preview_token": route["route_preview_token"], "name": "Synthetic Round", "sport_type": "hiking", "profile": "hiking-mountain", "geometry_geojson": route["geometry_geojson"]})
				return args
			}
			args := plan(b)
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
			if routes() != 1 || previews() != 0 {
				t.Fatalf("after saving: %d routes, %d previews", routes(), previews())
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
			if err != nil || found["count"] != 1 || found["refs_unavailable"] != true {
				t.Fatalf("places without references: %v, %v", found, err)
			}
		})
	}
}
