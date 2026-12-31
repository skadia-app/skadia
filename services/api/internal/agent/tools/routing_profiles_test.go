package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// directProfilesDir holds the named profiles of the direct routing service.
func directProfilesDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name+".brf"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// useNativeProfiles loads the costs that ship with the native router.
func useNativeProfiles(t *testing.T) {
	t.Helper()
	if _, err := routing.LoadBuiltinProfiles(filepath.Join("..", "..", "..", "..", "..", "config", "badrouter")); err != nil {
		t.Fatal(err)
	}
}

var mountainBiking = []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}}

func insertOwnRoutingProfile(t *testing.T, db *database.DB, userID, name, base, config string, filters sport.ModifierFilters) *database.RoutingProfile {
	t.Helper()
	predicates := routing.DefaultPredicates(base)
	p, err := db.CreateRoutingProfile(t.Context(), userID, name, base, predicates, filters, []byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func insertSharedRoutingProfile(t *testing.T, owner *database.DB, name, base, config string) *database.RoutingProfile {
	t.Helper()
	p, err := owner.UpsertGlobalProfile(dbaccount.System(t.Context(), dbaccount.Maps), name, base, routing.DefaultPredicates(base), sport.ModifierFilters{}, []byte(config), "system")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = owner.Pool.Exec(context.Background(), `DELETE FROM routing_profiles WHERE id=$1`, p.ID)
	})
	return p
}

// profileFixture is an account with access to the native and the direct
// profiles.
type profileFixture struct {
	owner  *database.DB
	db     *database.DB
	userID string
	deps   *Deps
}

func newProfileFixture(t *testing.T) profileFixture {
	t.Helper()
	useNativeProfiles(t)
	pool := testdb.Open(t)
	fx := profileFixture{owner: &database.DB{Pool: pool}, userID: insertRouteToolUser(t, pool, "profiles")}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, fx.userID) })
	bound, accounts := strict.Open(t)
	fx.db = &database.DB{Pool: bound, Accounts: accounts}
	fx.deps = &Deps{
		DB: fx.db, routeFiles: (&routeFileLog{}).files(), BRouterProfilesDir: directProfilesDir(t, "hiking-mountain", "gravel"),
		RouteGoalSuggester: func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
			t.Error("the suggestion search was asked")
			return RouteGoalSuggestionResponse{}, nil
		},
	}
	return fx
}

func (fx profileFixture) ctx(t *testing.T) context.Context {
	return dbaccount.Authenticated(t.Context(), fx.userID, false, false)
}

func (fx profileFixture) list(t *testing.T, userID, args string) map[string]any {
	t.Helper()
	got, err := executeListRoutingProfiles(dbaccount.Authenticated(t.Context(), userID, false, false), fx.deps, userID, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	return got.(map[string]any)
}

func listedProfile(result map[string]any, key string) map[string]any {
	for _, item := range result["profiles"].([]map[string]any) {
		if item["key"] == key {
			return item
		}
	}
	return nil
}

func TestRoutingProfileChoice(t *testing.T) {
	all := func(key, label string, predicates []sport.Predicate, uses ...profileUse) routingProfile {
		return routingProfile{key: key, label: label, predicates: predicates, uses: uses}
	}
	hiking := []sport.Predicate{{Sport: "hiking"}}
	profiles := routingProfiles{all: []routingProfile{
		all("id-1", "Gravel", hiking, profileUseRoundTrip),
		all("id-2", "gravel", mountainBiking, profileUseRoundTrip),
		all("id-3", "Twin", hiking, profileUseRoundTrip),
		all("id-4", "Twin", hiking, profileUseRoundTrip),
		all("id-5", "id-1", hiking, profileUseRoundTrip),
		all("gravel", "gravel", mountainBiking, profileUseDirect),
		all("hiking-mountain", "hiking-mountain", hiking, profileUseDirect),
	}}
	for _, tc := range []struct {
		name, key  string
		use        profileUse
		want       string
		reason     string
		candidates []string
	}{
		{"by ID", "id-1", profileUseRoundTrip, "id-1", "", nil},
		{"the key comes before a label", " gravel ", profileUseDirect, "gravel", "", nil},
		{"by a label of its own", "Gravel", profileUseRoundTrip, "id-1", "", nil},
		{"a shared label", "Twin", profileUseRoundTrip, "", "ambiguous_profile", []string{"id-3", "id-4"}},
		{"a shared label that suits nobody", "Twin", profileUseDirect, "", "profile_not_for_direct", []string{"hiking-mountain", "gravel"}},
		{"unknown", "no-such-profile", profileUseDirect, "", "unknown_profile", nil},
		{"round trips offer the same name first", "gravel", profileUseRoundTrip, "", "profile_not_for_round_trip", []string{"id-2", "id-1", "id-3"}},
		{"a native profile is never replaced", "id-3", profileUseDirect, "", "profile_not_for_direct", []string{"hiking-mountain", "gravel"}},
		{"no base for a variant", "id-3", profileUseVariantBase, "", "profile_not_for_variant_base", nil},
	} {
		got, block := profiles.choose(tc.key, tc.use)
		if got.key != tc.want || (block != nil) != (tc.reason != "") {
			t.Errorf("%s: %q, %+v", tc.name, got.key, block)
			continue
		}
		if block == nil {
			continue
		}
		var keys []string
		if rows, ok := block.details["candidates"].([]map[string]any); ok {
			for _, row := range rows {
				keys = append(keys, row["key"].(string))
			}
		}
		if block.reason != tc.reason || block.nextStep == "" || !slices.Equal(keys, tc.candidates) {
			t.Errorf("%s: %+v, want %s with %v", tc.name, block, tc.reason, tc.candidates)
		}
	}
	profiles.directBlock = &routeBlock{reason: "direct_profiles_unknown"}
	if _, block := profiles.choose("id-1", profileUseDirect); block == nil || block.reason != "direct_profiles_unknown" {
		t.Errorf("without a view of the direct profiles: %+v", block)
	}
}

func TestDirectProfilesAreTheInstalledOnes(t *testing.T) {
	keys := func(profiles routingProfiles) (out []string) {
		for _, p := range profiles.all {
			out = append(out, p.key)
		}
		return out
	}
	installed := directRoutingProfiles(t.Context(), &Deps{BRouterProfilesDir: directProfilesDir(t, "hiking-mountain", "synthetic-own", "lookups")})
	if got := keys(installed); installed.directBlock != nil || !slices.Equal(got, []string{"hiking-mountain"}) {
		t.Errorf("installed: %v, %+v", got, installed.directBlock)
	}
	unknown := directRoutingProfiles(t.Context(), &Deps{BRouterProfilesDir: filepath.Join(t.TempDir(), "synthetic-private")})
	if unknown.all != nil || unknown.directBlock == nil || unknown.directBlock.reason != "direct_profiles_unknown" {
		t.Errorf("without the directory: %+v", unknown)
	}
	off := directRoutingProfiles(t.Context(), &Deps{BRouterProfilesDir: directProfilesDir(t, "gravel"), CapabilityProvider: func(context.Context) capabilities.Capabilities { return capabilities.Capabilities{} }})
	if off.all != nil || off.directBlock == nil || off.directBlock.reason != "direct_routing_unavailable" {
		t.Errorf("without direct routing: %+v", off)
	}
}

func TestSportWishNamesOneSport(t *testing.T) {
	yes, no := new(true), new(false)
	for _, tc := range []struct {
		query    string
		named    sport.ModifierFilters
		fragment string
	}{
		{"e-mtb", sport.ModifierFilters{IsElectric: no}, "contradicts is_electric"},
		{"synthetic sport 7", sport.ModifierFilters{}, "complete name"},
	} {
		_, err := resolveSportWish(tc.query, tc.named)
		if text := inputError(t, err); !strings.Contains(text, tc.fragment) || strings.Contains(text, "7") {
			t.Errorf("%s: %s", tc.query, text)
		}
	}
	wish, err := resolveSportWish("e-mtb", sport.ModifierFilters{})
	if err != nil || wish.tuple == nil || wish.modifiers.IsElectric == nil || !*wish.modifiers.IsElectric {
		t.Fatalf("e-mtb: %+v, %v", wish, err)
	}
	electric := routingProfile{predicates: mountainBiking, filters: sport.ModifierFilters{IsElectric: yes}}
	if open, ok := wish.fits(electric); !ok || len(open) != 0 {
		t.Errorf("e-mtb and an electric profile: %v, %t", open, ok)
	}
	if open, ok := (sportWish{}).fits(electric); !ok || !slices.Equal(open, []string{"is_electric"}) {
		t.Errorf("nobody named the drive: %v, %t", open, ok)
	}
	if _, ok := (sportWish{modifiers: sport.ModifierFilters{IsElectric: no}}).fits(electric); ok {
		t.Error("a profile for electric bikes suits a bike without")
	}
	if _, ok := wish.fits(routingProfile{}); ok {
		t.Error("a profile of unknown sports suits a named sport")
	}
}

func TestListRoutingProfiles(t *testing.T) {
	fx := newProfileFixture(t)
	foreign := insertRouteToolUser(t, fx.owner.Pool, "foreign")
	t.Cleanup(func() { _, _ = fx.owner.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, foreign) })
	shared := insertSharedRoutingProfile(t, fx.owner, "Synthetic "+uuid.NewString(), "mtb", `{"max_mtb_scale":0}`)
	own := insertOwnRoutingProfile(t, fx.owner, fx.userID, shared.Name, "mtb", `{"forest_bonus":0.9,"max_mtb_scale":3}`, sport.ModifierFilters{IsElectric: new(true)})
	hike := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Hike", "hiking", `{}`, sport.ModifierFilters{})
	broken := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Broken", "mtb", `{"forest_bonus":"synthetic-secret"}`, sport.ModifierFilters{})
	other := insertOwnRoutingProfile(t, fx.owner, foreign, "Synthetic Foreign", "mtb", `{}`, sport.ModifierFilters{})

	all := fx.list(t, fx.userID, `{}`)
	if all["count"] != len(all["profiles"].([]map[string]any)) || all["change_keys"] != nil || all["direct_routes"] != nil {
		t.Errorf("whole list: %v", all)
	}
	if listedProfile(all, other.ID) != nil {
		t.Error("the profile of another account is listed")
	}
	mine := listedProfile(all, own.ID)
	if mine == nil || mine["editable"] != true || mine["engine"] != "badrouter" || !slices.Equal(mine["suited_for"].([]profileUse), []profileUse{profileUseVariantBase, profileUseRoundTrip}) ||
		!slices.Equal(mine["needs_clarification"].([]string), []string{"is_electric"}) {
		t.Errorf("own profile: %v", mine)
	}
	if limits := mine["difficulty_limits"].(map[string]any); limits["max_mtb_scale"] != 3 || limits["max_sac_scale"] != "no_limit" {
		t.Errorf("limits of the own profile: %v", limits)
	}
	if values := mine["own_values"].(map[string]any); values["forest_bonus"] == nil || values["path_cost"] != nil {
		t.Errorf("own values: %v", values)
	}
	theirs := listedProfile(all, shared.ID)
	if theirs == nil || theirs["editable"] != false || theirs["difficulty_limits"].(map[string]any)["max_mtb_scale"] != "no_limit" {
		t.Errorf("shared profile: %v", theirs)
	}
	if bad := listedProfile(all, broken.ID); bad == nil || len(bad["suited_for"].([]profileUse)) != 0 || strings.Contains(mustRouteJSON(t, bad), "secret") {
		t.Errorf("profile that cannot be read: %v", bad)
	}
	direct := listedProfile(all, "hiking-mountain")
	if direct == nil || direct["engine"] != "brouter" || !slices.Equal(direct["suited_for"].([]profileUse), []profileUse{profileUseDirect}) || len(direct["profile_params"].([]string)) == 0 {
		t.Errorf("direct profile: %v", direct)
	}
	if listedProfile(all, "trekking") != nil {
		t.Error("a direct profile that is not installed is listed")
	}

	for _, tc := range []struct {
		args       string
		in, out    []string
		changeKeys bool
	}{
		{`{"sport_query":"e-mtb"}`, []string{own.ID, shared.ID}, []string{hike.ID, "hiking-mountain"}, false},
		{`{"is_electric":false}`, []string{shared.ID, hike.ID}, []string{own.ID}, false},
		{`{"intent":"direct"}`, []string{"gravel", "hiking-mountain"}, []string{own.ID, shared.ID}, false},
		{`{"intent":"round_trip"}`, []string{own.ID, shared.ID, hike.ID}, []string{broken.ID, "gravel"}, false},
		{`{"intent":"variant_base"}`, []string{own.ID, shared.ID, hike.ID}, []string{broken.ID, "gravel"}, true},
	} {
		got := fx.list(t, fx.userID, tc.args)
		for _, key := range tc.in {
			if listedProfile(got, key) == nil {
				t.Errorf("%s: %s is missing", tc.args, key)
			}
		}
		for _, key := range tc.out {
			if listedProfile(got, key) != nil {
				t.Errorf("%s: %s is listed", tc.args, key)
			}
		}
		if (got["change_keys"] != nil) != tc.changeKeys {
			t.Errorf("%s: change keys %v", tc.args, got["change_keys"])
		}
	}

	fx.deps.BRouterProfilesDir = filepath.Join(t.TempDir(), "gone")
	if got := fx.list(t, fx.userID, `{}`); got["direct_routes"].(map[string]any)["reason"] != "direct_profiles_unknown" || listedProfile(got, own.ID) == nil {
		t.Errorf("without a view of the direct profiles: %v", got["direct_routes"])
	}
	if got := fx.list(t, fx.userID, `{"intent":"round_trip"}`); got["direct_routes"] != nil {
		t.Errorf("round trips report the direct profiles: %v", got["direct_routes"])
	}
}

func mustRouteJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A stored profile belongs to the native router. The direct tools neither turn
// it into a similar profile nor drop what it asks for.
func TestDirectToolsRefuseStoredProfiles(t *testing.T) {
	fx := newProfileFixture(t)
	own := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Gravel", "gravel", `{"forest_bonus":0.9}`, sport.ModifierFilters{})
	fx.deps.BRouterURL = "http://127.0.0.1:1"
	for _, key := range []string{own.ID, own.Name} {
		for name, call := range map[string]struct {
			run  func(context.Context, *Deps, string, json.RawMessage) (any, error)
			args string
		}{
			"plan_route":         {executePlanRoute, `{"waypoints":[[11,48],[11.1,48.1]],"profile":"` + key + `"}`},
			"plan_route_between": {executePlanRouteBetween, `{"from":{"lat":48,"lng":11},"to":{"lat":48.1,"lng":11.1},"profile_key":"` + key + `"}`},
		} {
			got, err := call.run(fx.ctx(t), fx.deps, fx.userID, json.RawMessage(call.args))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			block := got.(map[string]any)
			candidates, _ := block["candidates"].([]map[string]any)
			if block["reason"] != "profile_not_for_direct" || len(candidates) == 0 || candidates[0]["key"] != "gravel" {
				t.Errorf("%s with %q: %v", name, key, block)
			}
		}
	}
}
