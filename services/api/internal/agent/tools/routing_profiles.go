package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// profileUse is something a routing profile can be chosen for.
type profileUse string

const (
	profileUseDirect      profileUse = "direct"
	profileUseRoundTrip   profileUse = "round_trip"
	profileUseVariantBase profileUse = "variant_base"
)

// routingProfile is a profile the assistant may name. A stored profile keeps
// its row, so that a tool works with exactly the profile that was chosen.
type routingProfile struct {
	key         string
	label       string
	baseProfile string
	source      string
	editable    bool
	predicates  []sport.Predicate
	filters     sport.ModifierFilters
	uses        []profileUse
	// row is nil for a profile of the direct routing service.
	row *database.RoutingProfile
}

func (p routingProfile) suits(use profileUse) bool { return slices.Contains(p.uses, use) }

func (p routingProfile) engine() string {
	if p.row == nil {
		return "brouter"
	}
	return "badrouter"
}

// config returns the stored settings of a native profile.
func (p routingProfile) config() (routing.ProfileConfig, error) {
	if p.row == nil {
		return routing.ProfileConfig{}, errors.New("not a stored routing profile")
	}
	return routing.StoredProfile(p.row.BaseProfile, p.row.Config)
}

func (p routingProfile) version() string {
	if p.row == nil {
		return "filesystem:" + p.key
	}
	return p.source + ":" + p.key + ":" + p.row.UpdatedAt.UTC().Format(time.RFC3339Nano)
}

// routingProfiles are the profiles of a call.
type routingProfiles struct {
	all []routingProfile
	// directBlock says why there is no profile for a direct route.
	directBlock *routeBlock
}

// loadRoutingProfiles returns what the user may choose: the own and the shared
// profiles of the native router, and the installed profiles of the direct
// routing service the tools support.
func loadRoutingProfiles(ctx context.Context, deps *Deps, userID string) (routingProfiles, error) {
	out := directRoutingProfiles(ctx, deps)
	if deps == nil || deps.DB == nil || !featureAvailable(ctx, deps, capabilities.KeyBadRouter) {
		return out, nil
	}
	rows, err := deps.DB.ListRoutingProfiles(ctx, userID)
	if err != nil {
		return routingProfiles{}, fmt.Errorf("list routing profiles: %w", err)
	}
	roundTrips := deps.RouteGoalSuggester != nil && featureAvailable(ctx, deps, capabilities.KeyRouteSuggestion)
	native := make([]routingProfile, len(rows))
	for i := range rows {
		native[i] = nativeRoutingProfile(rows[i], userID, roundTrips)
	}
	out.all = append(native, out.all...)
	return out, nil
}

func featureAvailable(ctx context.Context, deps *Deps, key string) bool {
	reason, _ := capabilityUnavailableReason(ctx, deps, key)
	return reason == ""
}

func nativeRoutingProfile(row database.RoutingProfile, userID string, roundTrips bool) routingProfile {
	p := routingProfile{
		key: row.ID, label: row.Name, baseProfile: row.BaseProfile, source: row.Source,
		editable: row.EditableBy(userID), filters: row.ModifierFilters, row: &row,
	}
	// A profile whose sports cannot be read suits none.
	p.predicates, _ = row.SportPredicates()
	// Costs that cannot be read in full are no choice for anything.
	cfg, err := p.config()
	if err == nil {
		_, err = routing.CompleteProfile(cfg)
	}
	if err == nil {
		p.uses = append(p.uses, profileUseVariantBase)
		if roundTrips {
			p.uses = append(p.uses, profileUseRoundTrip)
		}
	}
	return p
}

// directRoutingProfiles returns the installed profiles the direct tools know.
// It looks up nothing personal.
func directRoutingProfiles(ctx context.Context, deps *Deps) routingProfiles {
	if !featureAvailable(ctx, deps, capabilities.KeyBRouter) {
		return routingProfiles{directBlock: &routeBlock{reason: "direct_routing_unavailable", nextStep: "tell_the_user"}}
	}
	installed, err := routing.InstalledBRouterProfiles(configuredBRouterProfilesDir(deps))
	if err != nil {
		return routingProfiles{directBlock: &routeBlock{reason: "direct_profiles_unknown", nextStep: "ask_admin_to_check_routing_data"}}
	}
	var out routingProfiles
	for _, name := range routing.BRouterProfileNames() {
		if !slices.Contains(installed, name) {
			continue
		}
		out.all = append(out.all, routingProfile{
			key: name, label: name, baseProfile: name, source: routing.SourceFilesystem,
			predicates: routing.BRouterProfilePredicates(name), uses: []profileUse{profileUseDirect},
		})
	}
	return out
}

func configuredBRouterProfilesDir(deps *Deps) string {
	return configuredDir(depsValue(deps, "brouter_profiles"), "BROUTER_PROFILES_DIR", "/data/brouter/profiles")
}

// choose returns the profile a call names for a use. The key comes before the
// name; a name several profiles share is a question for the user. A profile
// that does not suit the use is never replaced by a similar one.
func (ps routingProfiles) choose(key string, use profileUse) (routingProfile, *routeBlock) {
	p, block := ps.find(key)
	switch {
	case use == profileUseDirect && ps.directBlock != nil:
		return routingProfile{}, ps.directBlock
	case block != nil:
		// Which of several is meant does not matter when none suits the use.
		named := ps.named(key)
		if len(named) == 0 || slices.ContainsFunc(named, func(o routingProfile) bool { return o.suits(use) }) {
			return routingProfile{}, block
		}
		return routingProfile{}, ps.unsuitedBlock(named[0], use)
	case !p.suits(use):
		return routingProfile{}, ps.unsuitedBlock(p, use)
	}
	return p, nil
}

// named returns the profiles of a name.
func (ps routingProfiles) named(name string) []routingProfile {
	name = strings.TrimSpace(name)
	return slices.DeleteFunc(slices.Clone(ps.all), func(p routingProfile) bool { return p.label != name })
}

func (ps routingProfiles) find(key string) (routingProfile, *routeBlock) {
	key = strings.TrimSpace(key)
	if i := slices.IndexFunc(ps.all, func(p routingProfile) bool { return p.key == key }); i >= 0 {
		return ps.all[i], nil
	}
	switch named := ps.named(key); len(named) {
	case 0:
		return routingProfile{}, unknownProfileBlock()
	case 1:
		return named[0], nil
	default:
		return routingProfile{}, &routeBlock{
			reason: "ambiguous_profile", nextStep: "ask_which_profile_key",
			details: map[string]any{"candidates": profileCandidates(named)},
		}
	}
}

func profileNotFor(use profileUse) string { return "profile_not_for_" + string(use) }

// unsuitedBlock names profiles that suit the use, those for the same sports
// first.
func (ps routingProfiles) unsuitedBlock(p routingProfile, use profileUse) *routeBlock {
	others := slices.DeleteFunc(slices.Clone(ps.all), func(o routingProfile) bool { return !o.suits(use) })
	slices.SortStableFunc(others, func(a, b routingProfile) int {
		return cmp.Compare(kinship(b, p), kinship(a, p))
	})
	b := &routeBlock{reason: profileNotFor(use), nextStep: "ask_for_one_of_the_candidates", details: map[string]any{}}
	if len(others) == 0 {
		b.nextStep = "tell_the_user"
	}
	addCandidates(b, others)
	return b
}

// addCandidates names a few profiles in a block.
func addCandidates(b *routeBlock, profiles []routingProfile) {
	if len(profiles) == 0 {
		return
	}
	b.details["candidates"] = profileCandidates(profiles[:min(len(profiles), maxRouteExamples)])
	if len(profiles) > maxRouteExamples {
		b.details["more"] = true
	}
}

// kinship ranks how close two profiles are: the same name, then a shared
// sport.
func kinship(a, b routingProfile) int {
	switch {
	case a.label == b.label:
		return 2
	case slices.ContainsFunc(a.predicates, func(p sport.Predicate) bool {
		return slices.ContainsFunc(b.predicates, func(q sport.Predicate) bool {
			return p.Sport == q.Sport && (p.SubType == nil || q.SubType == nil || *p.SubType == *q.SubType)
		})
	}):
		return 1
	default:
		return 0
	}
}

func profileCandidates(profiles []routingProfile) []map[string]any {
	out := make([]map[string]any, len(profiles))
	for i, p := range profiles {
		out[i] = map[string]any{"key": p.key, "label": p.label, "source": p.source, "base_profile": p.baseProfile}
	}
	return out
}

func unknownProfileBlock() *routeBlock {
	return &routeBlock{reason: "unknown_profile", nextStep: "choose_from_list_routing_profiles"}
}

// sportWish is the sport of a request with everything known about it.
type sportWish struct {
	tuple     *sport.Tuple
	modifiers sport.ModifierFilters
}

// resolveSportWish reads the sport of a call. Only the complete name of one
// sport counts. What the name settles must not contradict the modifiers.
func resolveSportWish(query string, named sport.ModifierFilters) (sportWish, error) {
	if query == "" {
		return sportWish{modifiers: named}, nil
	}
	match, err := sport.ResolveSportName(query)
	switch {
	case errors.Is(err, sport.ErrSportNameAmbiguous):
		return sportWish{}, agent.ToolInputError("sport_query fits several sports; ask the user which one")
	case err != nil:
		return sportWish{}, agent.ToolInputError("sport_query must be the complete name of one sport; ask the user")
	}
	joined, conflicts := sport.JoinModifiers(named, match.Patch)
	if len(conflicts) > 0 {
		return sportWish{}, agent.ToolInputError("sport_query contradicts " + strings.Join(conflicts, ", ") + "; ask the user")
	}
	return sportWish{tuple: &match.Tuple, modifiers: joined}, nil
}

// fits reports whether a profile suits the wish. open lists the modifiers the
// profile depends on and nobody named.
func (w sportWish) fits(p routingProfile) (open []string, ok bool) {
	if w.tuple != nil && (len(p.predicates) == 0 || !sport.PredicatesMatch(p.predicates, w.tuple.SportType, &w.tuple.SubType)) {
		return nil, false
	}
	return sport.CompareModifiers(p.filters, w.modifiers)
}

type listRoutingProfilesArgs struct {
	SportQuery string     `json:"sport_query,omitempty"`
	Intent     profileUse `json:"intent,omitempty"`
	sport.ModifierFilters
}

func ListRoutingProfilesTool() *Tool {
	return &Tool{
		Name:   "list_routing_profiles",
		Group:  GroupRouting,
		Rights: rightsIn(agent.ScopePlanning),
		// Own profiles plus instance profiles (user_id IS NULL) and built-in
		// profile names: text an admin or the system wrote counts as trusted.
		ForeignText: ForeignTextNone,
		Input:       explained,
		Description: "List the routing profiles the user can choose and what each suits. suited_for direct is for plan_route and plan_route_between, " +
			"round_trip for suggest_route_goal, variant_base for a new variant; with that intent the result also names the settings a variant can change. Pass the key on, a label can stand for several profiles. " +
			"needs_clarification names what to ask the user before using the profile.",
		ExternalDescription: "List the routing profiles the user can choose and what each suits. suited_for direct is for plan_route and plan_route_between, " +
			"round_trip for suggest_route_goal. Pass the key on, a label can stand for several profiles. " +
			"needs_clarification names what to ask the user before using the profile.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"sport_query":{"type":"string","minLength":1,"description":"Complete name of one sport"},"intent":{"type":"string","enum":["direct","round_trip","variant_base"]},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: false,
		ExecuteRead: executeListRoutingProfiles,
		RequiredCapabilities: []string{
			capabilities.KeyRouting,
		},
	}
}

func executeListRoutingProfiles(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args listRoutingProfilesArgs
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, fmt.Errorf("decode list_routing_profiles args: %w", err)
		}
	}
	wish, err := resolveSportWish(args.SportQuery, args.ModifierFilters)
	if err != nil {
		return nil, err
	}
	profiles, err := loadRoutingProfiles(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for _, p := range profiles.all {
		open, ok := wish.fits(p)
		if !ok || args.Intent != "" && !p.suits(args.Intent) {
			continue
		}
		items = append(items, p.listItem(open))
	}
	result := map[string]any{"profiles": items, "count": len(items)}
	if args.Intent == profileUseVariantBase {
		result["change_keys"] = routing.ProfileConfigOverrideParamKeys()
	}
	if profiles.directBlock != nil && (args.Intent == "" || args.Intent == profileUseDirect) {
		result["direct_routes"] = profiles.directBlock.result()
	}
	return result, nil
}

func (p routingProfile) listItem(open []string) map[string]any {
	item := map[string]any{
		"key": p.key, "label": p.label, "engine": p.engine(), "base_profile": p.baseProfile,
		"source": p.source, "editable": p.editable, "suited_for": append([]profileUse{}, p.uses...),
	}
	if len(p.predicates) > 0 {
		item["predicates"] = p.predicates
	} else {
		item["sports"] = "unknown"
	}
	if p.filters != (sport.ModifierFilters{}) {
		item["modifier_filters"] = p.filters
	}
	if len(open) > 0 {
		item["needs_clarification"] = open
	}
	if p.row == nil {
		item["profile_params"] = routing.BRouterProfileParamKeys(p.key)
		return item
	}
	cfg, err := p.config()
	if err != nil {
		return item
	}
	if own, err := routing.ProfileDeviations(cfg); err == nil && len(own) > 0 {
		item["own_values"] = own
	}
	if complete, err := routing.CompleteProfile(cfg); err == nil {
		item["difficulty_limits"] = map[string]any{
			"max_sac_scale": difficultyLimit(complete.MaxSacScale),
			"max_mtb_scale": difficultyLimit(complete.MaxMtbScale),
		}
	}
	return item
}

// difficultyLimit describes a limit of a profile. Zero lets every grade pass,
// so it is no limit.
func difficultyLimit(limit *int) any {
	if limit == nil || *limit <= 0 {
		return "no_limit"
	}
	return *limit
}
