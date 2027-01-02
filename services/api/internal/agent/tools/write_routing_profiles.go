package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type createRoutingProfileVariantArgs struct {
	BaseProfileKey string                     `json:"base_profile_key"`
	Name           string                     `json:"name"`
	Changes        map[string]json.RawMessage `json:"changes"`
	// PreparedBaseVersion is the content of the base the user confirms. Only
	// the server sets it.
	PreparedBaseVersion string `json:"prepared_base_version,omitempty"`
}

var createRoutingProfileVariantInputSchema = json.RawMessage(`{"type":"object","required":["base_profile_key","name","changes"],"properties":{"base_profile_key":{"type":"string","minLength":1},"name":{"type":"string","minLength":1,"description":"The name the user chose"},"changes":{"type":"object","minProperties":1,"additionalProperties":{"type":["number","boolean"]}},"prepared_base_version":{"type":"string","description":"Set by the server. Omit this field."}},"additionalProperties":false}`)

func RegisterRoutingProfileWriteTools(reg *Registry) {
	reg.Register(CreateRoutingProfileVariantTool())
}

var variantInput = InputHelp{Explain: true, Correct: retiredInputs("activate_for", "intent", "name_hint")}

func CreateRoutingProfileVariantTool() *Tool {
	const variantSettings = "base_profile_key is a key from list_routing_profiles suited for variant_base; " +
		"with that intent the list also names the settings changes can hold. " +
		"For max_sac_scale and max_mtb_scale, -1 removes the limit and 0 sets T0 (ungraded only) or S0 respectively."
	return &Tool{
		Name:        "create_routing_profile_variant",
		Group:       GroupRouting,
		Rights:      rightsIn(agent.ScopePlanning),
		ForeignText: ForeignTextNone,
		Impact:      impactSingle,
		Input:       variantInput,
		Description: "Save a changed copy of a routing profile under a new name, after the user confirms it. " +
			variantSettings + " Ask the user for the name. The base stays as it is and the copy is not made a default.",
		ExternalDescription: "Ask the user to let a changed copy of a routing profile be saved under a new name. Nothing changes until the user approves it in Skadia. " +
			variantSettings + " The base stays as it is and the copy is not made a default.",
		InputSchema:          createRoutingProfileVariantInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalApproval, ServerFields: []string{"prepared_base_version"}},
		RequiredCapabilities: []string{capabilities.KeyBadRouter},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeCreateRoutingProfileVariant,
		SummaryParams:        []string{"base", "profile"},
		PrepareWrite:         prepareCreateRoutingProfileVariant,
		ExecuteWrite:         executeCreateRoutingProfileVariant,
		RepeatsFinished:      repeatsFinishedVariant,
	}
}

func summarizeCreateRoutingProfileVariant(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (WriteSummary, error) {
	prepared, err := prepareCreateRoutingProfileVariant(ctx, deps, userID, raw)
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
}

// prepareCreateRoutingProfileVariant binds the confirmation to the base as it
// is now: its ID and its content.
func prepareCreateRoutingProfileVariant(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	args, err := parseVariantArgs(raw)
	if err != nil {
		return nil, err
	}
	profiles, err := loadRoutingProfiles(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	base, block := profiles.choose(args.BaseProfileKey, profileUseVariantBase)
	if block != nil {
		return nil, variantBaseError(block)
	}
	for _, p := range profiles.all {
		if p.editable && p.label == args.Name {
			return nil, errVariantNameTaken
		}
	}
	variant, err := buildRoutingProfileVariant(*base.row, args)
	if err != nil {
		return nil, err
	}
	args.BaseProfileKey, args.PreparedBaseVersion = base.key, variant.baseVersion
	bound, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		// A profile shapes every later route, so a person decides each time.
		RequireManualConfirm: true,
		Summary:              fmt.Sprintf("Create routing profile variant '%s' from '%s'", args.Name, base.label),
		SummaryParams:        map[string]any{"profile": args.Name, "base": base.label},
		Preview: map[string]any{
			"kind": "routing_profile_variant", "name": args.Name,
			"base":       map[string]any{"key": base.key, "name": base.label, "base_profile": base.baseProfile, "own": base.editable},
			"predicates": variant.config.Predicates, "modifier_filters": variant.config.ModifierFilters,
			"changes": variant.changes,
		},
		Args: bound,
	}, nil
}

func executeCreateRoutingProfileVariant(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	if deps == nil || deps.Tx == nil {
		return nil, errors.New("transaction is required")
	}
	// A confirmation without the bound base is from before the binding.
	args, err := parseVariantArgs(raw)
	if err != nil || uuid.Validate(args.BaseProfileKey) != nil || args.PreparedBaseVersion == "" {
		return nil, errVariantUnbound
	}
	base, err := database.LockVisibleRoutingProfileTx(ctx, deps.Tx, userID, args.BaseProfileKey)
	if err != nil {
		return nil, err
	}
	if base == nil {
		return nil, errVariantBaseChanged
	}
	variant, err := buildRoutingProfileVariant(*base, args)
	if err != nil || variant.baseVersion != args.PreparedBaseVersion {
		return nil, errVariantBaseChanged
	}
	config, err := json.Marshal(variant.config)
	if err != nil {
		return nil, err
	}
	created, err := database.CreateRoutingProfileTx(ctx, deps.Tx, userID, args.Name, base.BaseProfile, variant.config.Predicates, variant.config.ModifierFilters, config)
	if errors.Is(err, database.ErrRoutingProfileNameTaken) {
		return nil, errVariantNameTaken
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status": "ok", "profile_key": created.ID, "name": created.Name, "base_profile": created.BaseProfile,
		"changes": variant.changes, "active_as_default": false,
	}, nil
}

const (
	errVariantNameTaken   = agent.ToolInputError("the user already has a routing profile of that name; ask for another name")
	errVariantBaseChanged = agent.ToolInputError("the base profile has changed or is gone; prepare the variant again")
	errVariantUnbound     = agent.ToolInputError("this confirmation is out of date; prepare the variant again")
	errVariantInvalid     = agent.ToolInputError("the changed profile would not be valid; check the changes and the base")
)

// variantBaseError words a block for a write tool, which has no blocked
// result.
func variantBaseError(block *routeBlock) error {
	switch block.reason {
	case "ambiguous_profile":
		return agent.ToolInputError("base_profile_key fits several profiles; list_routing_profiles names their keys, ask the user which one")
	case "unknown_profile":
		return agent.ToolInputError("base_profile_key is unknown; use a key from list_routing_profiles")
	default:
		return agent.ToolInputError("base_profile_key must name a profile suited for variant_base")
	}
}

func parseVariantArgs(raw json.RawMessage) (createRoutingProfileVariantArgs, error) {
	var args createRoutingProfileVariantArgs
	if err := validateArgs("create_routing_profile_variant", variantInput, createRoutingProfileVariantInputSchema, raw); err != nil {
		return args, err
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, fmt.Errorf("decode create_routing_profile_variant args: %w", err)
	}
	if args.Name = strings.TrimSpace(args.Name); args.Name == "" {
		return args, agent.ToolInputError("name must not be empty; ask the user for it")
	}
	return args, nil
}

// repeatsFinishedVariant reports whether a call repeats a finished one. It
// goes by the call alone, because the base may have changed or be gone since,
// and the finished call itself has taken the name. Older calls gave the name as
// a hint and stored the kind of the base in place of its ID.
func repeatsFinishedVariant(finished, repeated json.RawMessage) bool {
	type call struct {
		createRoutingProfileVariantArgs
		NameHint string `json:"name_hint"`
	}
	var a, b call
	if json.Unmarshal(finished, &a) != nil || json.Unmarshal(repeated, &b) != nil {
		return false
	}
	// A key other than an ID may be a label; which profile it stood for then
	// cannot be told any more.
	if a.BaseProfileKey != b.BaseProfileKey && uuid.Validate(b.BaseProfileKey) == nil {
		return false
	}
	name := func(c call) string { return strings.TrimSpace(c.Name + c.NameHint) }
	return name(a) == name(b) && maps.EqualFunc(a.Changes, b.Changes, func(x, y json.RawMessage) bool { return jsonEqualRaw(x, y) })
}

// routingProfileVariant is a base with the changes of a call.
type routingProfileVariant struct {
	config      routing.ProfileConfig
	changes     []map[string]any
	baseVersion string
}

// buildRoutingProfileVariant applies the changes to the complete base and runs
// the checks of the profile editor. Every change has to matter for a route.
func buildRoutingProfileVariant(base database.RoutingProfile, args createRoutingProfileVariantArgs) (routingProfileVariant, error) {
	before, err := routing.StoredProfile(base.BaseProfile, base.Config)
	if err == nil {
		before, err = routing.CompleteProfile(before)
	}
	if err != nil {
		return routingProfileVariant{}, err
	}
	predicates, err := base.SportPredicates()
	if err != nil {
		return routingProfileVariant{}, errVariantInvalid
	}
	keys := slices.Sorted(maps.Keys(args.Changes))
	after, err := changedProfile(before, args.Changes, keys, "")
	if err != nil {
		return routingProfileVariant{}, err
	}
	for _, key := range keys {
		without, err := changedProfile(before, args.Changes, keys, key)
		if err != nil {
			return routingProfileVariant{}, err
		}
		same, err := routing.SameRouting(after, without)
		if err != nil {
			return routingProfileVariant{}, errVariantInvalid
		}
		if same {
			return routingProfileVariant{}, agent.ToolInputError("changes." + key + " would change nothing in this profile; leave it out")
		}
	}
	after.Name = args.Name
	after, err = routing.CheckedProfile(after, &predicates, &base.ModifierFilters, nil)
	if err != nil {
		return routingProfileVariant{}, errVariantInvalid
	}
	out := routingProfileVariant{config: after}
	if out.changes, err = effectiveChanges(before, after); err != nil {
		return routingProfileVariant{}, err
	}
	out.baseVersion, err = baseProfileVersion(base, before, after.Predicates)
	return out, err
}

// changedProfile returns a copy of the profile with the changes, except the
// left out one.
func changedProfile(base routing.ProfileConfig, changes map[string]json.RawMessage, keys []string, leftOut string) (routing.ProfileConfig, error) {
	allowed := routing.ProfileConfigOverrideParamKeys()
	raw, err := json.Marshal(base)
	if err != nil {
		return routing.ProfileConfig{}, err
	}
	var out routing.ProfileConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return routing.ProfileConfig{}, err
	}
	for _, key := range keys {
		if key == leftOut {
			continue
		}
		if !slices.Contains(allowed, key) {
			return routing.ProfileConfig{}, agent.ToolInputError("changes holds an unknown setting; list_routing_profiles names them")
		}
		one, _ := json.Marshal(map[string]json.RawMessage{key: changes[key]})
		if err := json.Unmarshal(one, &out); err != nil {
			return routing.ProfileConfig{}, agent.ToolInputError("changes." + key + " has the wrong type")
		}
		if err := routing.ValidateProfileConfig(out); err != nil {
			return routing.ProfileConfig{}, agent.ToolInputError("changes." + key + " is out of range")
		}
	}
	return out, nil
}

// effectiveChanges lists the settings the router uses differently. Nil stands
// for a kind of way the profile blocks or a setting that is off.
func effectiveChanges(before, after routing.ProfileConfig) ([]map[string]any, error) {
	old, err := routing.EffectiveValues(before)
	if err != nil {
		return nil, err
	}
	now, err := routing.EffectiveValues(after)
	if err != nil {
		return nil, err
	}
	changes := []map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if !reflect.DeepEqual(old[key], now[key]) {
			changes = append(changes, map[string]any{"field": key, "old": old[key], "new": now[key]})
		}
	}
	return changes, nil
}

// baseProfileVersion identifies the complete content of a base, with the
// values of its built-in profile.
func baseProfileVersion(base database.RoutingProfile, complete routing.ProfileConfig, predicates []sport.Predicate) (string, error) {
	complete.Name, complete.SportTypes, complete.Predicates, complete.ModifierFilters = base.Name, nil, predicates, base.ModifierFilters
	raw, err := json.Marshal(struct {
		ID, Source string
		Profile    routing.ProfileConfig
	}{base.ID, base.Source, complete})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
