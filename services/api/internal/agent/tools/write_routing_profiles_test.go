package tools

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const variantTool = "create_routing_profile_variant"

func TestRoutingProfileVariantIsAlwaysConfirmable(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	tool := reg.tools[variantTool]
	if tool == nil || tool.Permission != PermissionWriteSafe || !tool.RequiresConfirmation || !tool.IsUserOwned || tool.PrepareWrite == nil || tool.ExecuteWrite == nil {
		t.Fatalf("tool = %+v", tool)
	}
	if err := validateSchema(tool.Name, tool.InputSchema); err != nil {
		t.Fatal(err)
	}
	request := agent.ToolCatalogRequest{Access: agent.Assistant()}
	if offers(reg.Catalog(request, defaultRights(), nil), tool.Name) || !offers(reg.Catalog(request, defaultRights(tool.Name), nil), tool.Name) {
		t.Error("the tool must be offered exactly when the user enabled it")
	}
}

func TestRoutingProfileVariantArguments(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for args, want := range map[string]string{
		`"changes":{"forest_bonus":0.8}`:                                            "name",
		`"name":"Synthetic"`:                                                        "changes",
		`"name":"Synthetic","changes":{}`:                                           "changes",
		`"name":"  ","changes":{"forest_bonus":0.8}`:                                "name must not be empty",
		`"name":"Synthetic","changes":{"forest_bonus":"synthetic-secret"}`:          "changes entries must be boolean or number",
		`"name":"Synthetic","changes":{"forest_bonus":0.8},"activate_for":"secret"`: "activate_for",
		`"name_hint":"secret","changes":{"forest_bonus":0.8}`:                       "name_hint",
		`"name":"Synthetic","changes":{"forest_bonus":0.8},"intent":"secret"`:       "intent",
	} {
		_, err := parseVariantArgs(json.RawMessage(`{"base_profile_key":"` + id + `",` + args + `}`))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}

func TestBuildRoutingProfileVariant(t *testing.T) {
	useNativeProfiles(t)
	base := func(config string) database.RoutingProfile {
		return database.RoutingProfile{
			ID: "00000000-0000-4000-8000-000000000001", Name: "Synthetic Base", BaseProfile: "mtb", Source: "user",
			Predicates: mountainBiking, ModifierFilters: sport.ModifierFilters{IsElectric: new(true)}, Config: json.RawMessage(config),
		}
	}
	build := func(config, changes string) (routingProfileVariant, error) {
		t.Helper()
		args := createRoutingProfileVariantArgs{Name: "Synthetic Copy"}
		if err := json.Unmarshal([]byte(changes), &args.Changes); err != nil {
			t.Fatal(err)
		}
		return buildRoutingProfileVariant(base(config), args)
	}

	got, err := build(`{"path_cost":2}`, `{"forest_bonus":0.9,"max_mtb_scale":4}`)
	if err != nil {
		t.Fatal(err)
	}
	// The whole variant differs from its base in the two named settings only.
	stored, err := routing.StoredProfile("mtb", []byte(`{"path_cost":2,"forest_bonus":0.9,"max_mtb_scale":4}`))
	if err != nil {
		t.Fatal(err)
	}
	if same, err := routing.SameRouting(got.config, stored); err != nil || !same {
		t.Errorf("costs of the variant: %+v, %v", got.config, err)
	}
	if got.config.Name != "Synthetic Copy" || got.config.ModifierFilters.IsElectric == nil || !reflect.DeepEqual(got.config.Predicates, mountainBiking) {
		t.Errorf("name, sports or filters of the variant: %+v", got.config)
	}
	if raw := mustRouteJSON(t, got.changes); raw != `[{"field":"forest_bonus","new":0.9,"old":0.3},{"field":"max_mtb_scale","new":4,"old":2}]` {
		t.Errorf("changes = %s", raw)
	}

	for name, tc := range map[string]struct{ config, changes, want string }{
		"unknown setting":       {`{}`, `{"synthetic_secret":1}`, "unknown setting"},
		"same value":            {`{}`, `{"forest_bonus":0.3}`, "changes.forest_bonus would change nothing"},
		"own value again":       {`{"forest_bonus":0.9}`, `{"forest_bonus":0.9}`, "changes.forest_bonus would change nothing"},
		"one of two has no use": {`{}`, `{"forest_bonus":0.9,"path_cost":0.8}`, "changes.path_cost would change nothing"},
		"wrong type":            {`{}`, `{"allow_steps":3}`, "changes.allow_steps has the wrong type"},
		"broken number":         {`{}`, `{"max_mtb_scale":2.5}`, "changes.max_mtb_scale has the wrong type"},
		"out of range":          {`{}`, `{"max_mtb_scale":99}`, "changes.max_mtb_scale is out of range"},
	} {
		_, err := build(tc.config, tc.changes)
		if text := inputError(t, err); !strings.Contains(text, tc.want) || strings.Contains(text, "secret") {
			t.Errorf("%s: %q, want %q", name, text, tc.want)
		}
	}

	// Every setting that decides a route counts for the version of the base,
	// the order of the stored keys does not.
	version := func(row database.RoutingProfile) string {
		t.Helper()
		v, err := buildRoutingProfileVariant(row, createRoutingProfileVariantArgs{Name: "x", Changes: map[string]json.RawMessage{"forest_bonus": json.RawMessage(`0.9`)}})
		if err != nil {
			t.Fatal(err)
		}
		return v.baseVersion
	}
	first := version(base(`{"path_cost":2,"turn_cost":40}`))
	if first != version(base(`{"turn_cost":40,"path_cost":2}`)) {
		t.Error("the order of the settings changes the version")
	}
	renamed, sports, filters := base(`{"path_cost":2,"turn_cost":40}`), base(`{"path_cost":2,"turn_cost":40}`), base(`{"path_cost":2,"turn_cost":40}`)
	renamed.Name, sports.Predicates, filters.ModifierFilters = "Other", []sport.Predicate{{Sport: "hiking"}}, sport.ModifierFilters{}
	for name, row := range map[string]database.RoutingProfile{
		"cost": base(`{"path_cost":2,"turn_cost":41}`), "name": renamed, "sports": sports, "filters": filters,
	} {
		if version(row) == first {
			t.Errorf("another %s keeps the version", name)
		}
	}
}

// Every setting the assistant may change can be shown with its old and new
// value.
func TestVariantSettingsHaveEffectiveValues(t *testing.T) {
	useNativeProfiles(t)
	values, err := routing.EffectiveValues(routing.ProfileConfig{Profile: "mtb"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range routing.ProfileConfigOverrideParamKeys() {
		if _, ok := values[key]; !ok {
			t.Errorf("%s has no effective value", key)
		}
	}
}

func TestRepeatsFinishedVariant(t *testing.T) {
	const id, other = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	finished := `{"base_profile_key":"` + id + `","name":"Synthetic","changes":{"forest_bonus":0.8},"prepared_base_version":"x"}`
	for _, tc := range []struct {
		name, finished, repeated string
		want                     bool
	}{
		{"by ID", finished, `{"base_profile_key":"` + id + `","name":" Synthetic ","changes":{"forest_bonus":0.80}}`, true},
		{"by label", finished, `{"base_profile_key":"Synthetic Base","name":"Synthetic","changes":{"forest_bonus":0.8}}`, true},
		{"older call", `{"base_profile_key":"gravel","name_hint":"Synthetic","changes":{"forest_bonus":0.8}}`, `{"base_profile_key":"gravel","name_hint":"Synthetic","changes":{"forest_bonus":0.8}}`, true},
		{"another base", finished, `{"base_profile_key":"` + other + `","name":"Synthetic","changes":{"forest_bonus":0.8}}`, false},
		{"another name", finished, `{"base_profile_key":"` + id + `","name":"Other","changes":{"forest_bonus":0.8}}`, false},
		{"another change", finished, `{"base_profile_key":"` + id + `","name":"Synthetic","changes":{"forest_bonus":0.7}}`, false},
		{"one more change", finished, `{"base_profile_key":"` + id + `","name":"Synthetic","changes":{"forest_bonus":0.8,"turn_cost":1}}`, false},
	} {
		if got := repeatsFinishedVariant(json.RawMessage(tc.finished), json.RawMessage(tc.repeated)); got != tc.want {
			t.Errorf("%s: %t", tc.name, got)
		}
	}
}

// A variant is a copy of the base the user confirmed, or nothing.
func TestRoutingProfileVariantIsBoundToItsBase(t *testing.T) {
	useNativeProfiles(t)
	fx := newGearToolFixture(t)
	b := newBoundTools(t, fx)
	name := "Synthetic " + uuid.NewString()
	shared := insertSharedRoutingProfile(t, fx.db, name, "gravel", `{"turn_cost":44}`)
	own := insertOwnRoutingProfile(t, fx.db, fx.userID, name, "gravel", `{"path_cost":2}`, sport.ModifierFilters{IsElectric: new(true)})
	ctx := dbaccount.Authenticated(t.Context(), fx.userID, false, false)
	request := func(base, copyName string) ToolExecutionRequest {
		return ToolExecutionRequest{Access: agent.Assistant(), UserID: fx.userID, SessionID: uuid.NewString(), ToolName: variantTool, ToolCallID: "variant",
			Args: json.RawMessage(`{"base_profile_key":"` + base + `","name":"` + copyName + `","changes":{"forest_bonus":0.8}}`)}
	}
	count := func() (n int) {
		t.Helper()
		if err := fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM routing_profiles WHERE user_id=$1`, fx.userID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	prepare := func(req ToolExecutionRequest) *PreparedAction {
		t.Helper()
		action, err := b.gateway.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: req.UserID, SessionID: req.SessionID, ToolCallID: req.ToolCallID, ToolName: req.ToolName, Args: req.Args,
		})
		if err != nil {
			t.Fatal(err)
		}
		return action
	}
	refuse := func(req ToolExecutionRequest, want string) {
		t.Helper()
		if _, err := b.gateway.PrepareConfirmation(ctx, req); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("prepare: %v, want %q", err, want)
		}
	}

	refuse(request(name, "Copy"), "fits several profiles")
	refuse(request("no-such-profile", "Copy"), "is unknown")
	refuse(request("hiking-mountain", "Copy"), "base_profile_key")
	refuse(request(own.ID, name), "already has a routing profile of that name")

	// The person sees what changes, and decides each time.
	req := request(own.ID, "Copy of mine")
	action := prepare(req)
	preview := action.Preview.(map[string]any)
	base := preview["base"].(map[string]any)
	if !action.Impact.RequireManualConfirm || preview["kind"] != "routing_profile_variant" || preview["name"] != "Copy of mine" ||
		base["key"] != own.ID || base["own"] != true || len(preview["changes"].([]map[string]any)) != 1 || preview["modifier_filters"].(sport.ModifierFilters).IsElectric == nil {
		t.Errorf("preview = %v, impact %+v", preview, action.Impact)
	}
	// Another profile of the same name does not matter to the bound base.
	if _, err := fx.db.UpsertGlobalProfile(dbaccount.System(t.Context(), dbaccount.Maps), name, "gravel", routing.DefaultPredicates("gravel"), sport.ModifierFilters{}, []byte(`{"turn_cost":45}`), "system"); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, b.gateway.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	result, err := b.gateway.ExecuteConfirmed(ctx, req)
	if err != nil {
		t.Fatalf("%v; refused %v", err, b.refused.list())
	}
	created := result.(map[string]any)
	row, err := fx.db.GetRoutingProfile(dbaccount.Authenticated(t.Context(), fx.userID, false, false), created["profile_key"].(string))
	if err != nil || row == nil {
		t.Fatalf("the created profile: %v, %v", row, err)
	}
	stored, err := routing.StoredProfile(row.BaseProfile, row.Config)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := routing.StoredProfile("gravel", []byte(`{"path_cost":2,"forest_bonus":0.8}`))
	if same, err := routing.SameRouting(stored, want); err != nil || !same || row.ModifierFilters.IsElectric == nil || created["active_as_default"] != false {
		t.Errorf("created %s, %v", row.Config, err)
	}

	// The base may change or go afterwards: the finished call answers with
	// what it did.
	if _, err := fx.pool.Exec(t.Context(), `DELETE FROM routing_profiles WHERE id=$1`, own.ID); err != nil {
		t.Fatal(err)
	}
	if again := prepare(req); again.Status != ActionStatusExecuted || again.ActionID != action.ActionID {
		t.Errorf("repeated call: %+v", again)
	}
	other := request(shared.ID, "Another")
	other.SessionID = req.SessionID
	if _, err := b.gateway.PrepareConfirmation(ctx, other); err == nil {
		t.Error("a different call took over the finished one")
	}

	// Between preview and confirmation the base changes, goes, or the name is
	// taken. Nothing is saved then.
	for _, tc := range []struct{ name, sql, want string }{
		{"changed base", `UPDATE routing_profiles SET config='{"turn_cost":46}' WHERE id=$1`, "has changed or is gone"},
		{"name taken", `INSERT INTO routing_profiles(user_id,name,base_profile,predicates,config) SELECT '` + fx.userID + `','name taken',base_profile,predicates,config FROM routing_profiles WHERE id=$1`, "already has a routing profile"},
		{"deleted base", `DELETE FROM routing_profiles WHERE id=$1`, "has changed or is gone"},
	} {
		req := request(shared.ID, tc.name)
		prepare(req)
		if _, err := fx.pool.Exec(t.Context(), tc.sql, shared.ID); err != nil {
			t.Fatal(err)
		}
		before := count()
		confirmEnvelopeTool(t, b.gateway.ExecutionEnvelope, req.SessionID, req.ToolCallID)
		if _, err := b.gateway.ExecuteConfirmed(ctx, req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if count() != before {
			t.Errorf("%s: a profile was saved", tc.name)
		}
	}
}

// A confirmation from before the binding, or with something else in place of
// the ID, is refused before the database is asked.
func TestRoutingProfileVariantNeedsTheBoundBase(t *testing.T) {
	fx := newGearToolFixture(t)
	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{
		`{"base_profile_key":"gravel","name_hint":"Synthetic","changes":{"forest_bonus":0.8}}`,
		`{"base_profile_key":"gravel","name":"Synthetic","changes":{"forest_bonus":0.8},"prepared_base_version":"x"}`,
		`{"base_profile_key":"00000000-0000-4000-8000-000000000001","name":"Synthetic","changes":{"forest_bonus":0.8}}`,
	} {
		_, err := executeCreateRoutingProfileVariant(t.Context(), &WriteExecutionDeps{Deps: &Deps{DB: fx.db}, Tx: tx}, fx.userID, json.RawMessage(args))
		if !errors.Is(err, errVariantUnbound) {
			t.Errorf("%s: %v", args, err)
		}
	}
}
