package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// writeSummaryParamNames maps every confirmable write tool to the sorted
// parameter names of its confirmation summary. The frontend translation
// chatPage.confirm.tools.<tool>.summary must use exactly these placeholders;
// tools declared without parameters map to an empty slice.
func writeSummaryParamNames() map[string][]string {
	reg := NewRegistry()
	RegisterAll(reg)
	out := make(map[string][]string)
	for _, tool := range writeToolsSorted(reg) {
		names := slices.Clone(tool.SummaryParams)
		sort.Strings(names)
		if names == nil {
			names = []string{}
		}
		out[tool.Name] = names
	}
	return out
}

func writeToolsSorted(r *Registry) []*Tool {
	var out []*Tool
	for _, tool := range r.tools {
		if tool.RequiresConfirmation && tool.ExecuteWrite != nil {
			out = append(out, tool)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var summaryParamName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func TestWriteToolsDeclareSummaryParams(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	tools := writeToolsSorted(reg)
	if len(tools) == 0 {
		t.Fatal("no write tools registered")
	}
	for _, tool := range tools {
		if tool.SummaryForUser == nil {
			t.Errorf("%s: write tool has no SummaryForUser", tool.Name)
		}
		if tool.SummaryWithoutParams {
			if len(tool.SummaryParams) != 0 {
				t.Errorf("%s: SummaryWithoutParams set but SummaryParams declared", tool.Name)
			}
			continue
		}
		if len(tool.SummaryParams) == 0 {
			t.Errorf("%s: declare SummaryParams or set SummaryWithoutParams", tool.Name)
		}
		seen := map[string]bool{}
		for _, name := range tool.SummaryParams {
			if !summaryParamName.MatchString(name) {
				t.Errorf("%s: summary param %q is not snake_case", tool.Name, name)
			}
			if seen[name] {
				t.Errorf("%s: duplicate summary param %q", tool.Name, name)
			}
			seen[name] = true
		}
	}
	table := writeSummaryParamNames()
	if len(table) != len(tools) {
		t.Errorf("writeSummaryParamNames has %d tools, want %d", len(table), len(tools))
	}
}

func TestTagDestructiveSummaryImpactParams(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()

	srcTagID := insertActivityToolTag(t, fx.pool, fx.userID, "Impact Source")
	ebikeID, _, err := database.EnsureSystemTagTx(ctx, fx.pool, fx.userID, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}
	runID := insertActivityToolActivity(t, fx.pool, fx.userID, "Morning Jog")
	if _, err := fx.db.AssignActivitiesToTag(ctx, srcTagID, fx.userID, []string{runID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}
	if _, err := fx.db.CreateRule(ctx, fx.userID, &model.AutomationRuleCreate{
		Name:            "Impact Rule",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + srcTagID + `"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	deps := &Deps{DB: fx.db, Readonly: fx.pool}

	delSummary, err := DeleteTagTool().SummaryForUser(ctx, deps, fx.userID, json.RawMessage(fmt.Sprintf(`{"tag_id":"%s"}`, srcTagID)))
	if err != nil {
		t.Fatalf("delete_tag SummaryForUser: %v", err)
	}
	if delSummary.Params["rules"] != 1 || delSummary.Params["direct_assignments"] != 1 {
		t.Fatalf("delete_tag params = %#v, want rules=1 assignments=1", delSummary.Params)
	}
	if !strings.Contains(delSummary.Text, "Affected rules (1)") {
		t.Fatalf("delete_tag fallback text = %q, want rule count", delSummary.Text)
	}

	mergeSummary, err := MergeTagsTool().SummaryForUser(ctx, deps, fx.userID, json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTagID, ebikeID)))
	if err != nil {
		t.Fatalf("merge_tags SummaryForUser: %v", err)
	}
	if mergeSummary.Params["rules"] != 1 || mergeSummary.Params["discarded_assignments"] != 1 {
		t.Fatalf("merge_tags params = %#v, want rules=1 discarded_assignments=1", mergeSummary.Params)
	}
	if !strings.Contains(mergeSummary.Text, "Affected rules (1)") || !strings.Contains(mergeSummary.Text, "Ineligible for their sport (1)") {
		t.Fatalf("merge_tags fallback text = %q, want rule and discarded counts", mergeSummary.Text)
	}
}

// TestWriteSummaryParamsMatchDeclaration runs every write tool's summary
// (PrepareWrite when present, SummaryForUser otherwise) on valid example
// arguments and requires exactly the declared parameter keys.
func TestWriteSummaryParamsMatchDeclaration(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := context.Background()
	activityID := fx.insertActivity(t, 1200, 600, 10, 10, 0, 0, 0)
	activityNamed := insertActivityToolActivity(t, fx.pool, fx.userID, "Morning Run")
	tagID := insertActivityToolTag(t, fx.pool, fx.userID, "Summary Tag")
	tagTarget := insertActivityToolTag(t, fx.pool, fx.userID, "Summary Target")
	componentID := fx.insertComponent(t, "Chain A", "bike.chain")
	componentB := fx.insertComponent(t, "Chain B", "bike.chain")
	rule := insertAutomationRuleToolRule(t, fx.db, fx.userID, "Summary Rule")
	useNativeProfiles(t)
	profile := insertOwnRoutingProfile(t, fx.db, fx.userID, "Summary Base", "gravel", `{}`, sport.ModifierFilters{})

	routeArgs := savedRouteExampleArgs(t, fx.db, fx.userID)

	q := func(format string, a ...any) json.RawMessage { return json.RawMessage(fmt.Sprintf(format, a...)) }
	examples := map[string]json.RawMessage{
		"update_activity_metadata":            q(`{"activity_id":"%s","fields":{"title":"New","description":"d"}}`, activityNamed),
		"rename_activity":                     q(`{"activity_id":"%s","title":"Renamed"}`, activityNamed),
		"tag_activity":                        q(`{"activity_id":"%s","tag_name":"Summary Tag","mode":"add"}`, activityNamed),
		"bulk_tag_activities":                 q(`{"tag_id":"%s","tag_name":"Summary Tag","mode":"add","activity_ids":["%s"]}`, tagID, activityNamed),
		"create_tag":                          q(`{"name":"Fresh Tag"}`),
		"update_tag":                          q(`{"tag_id":"%s","fields":{"name":"Renamed Tag","color":"#334455"}}`, tagID),
		"delete_tag":                          q(`{"tag_id":"%s"}`, tagID),
		"merge_tags":                          q(`{"source_tag_id":"%s","target_tag_id":"%s"}`, tagID, tagTarget),
		"create_automation_rule":              q(`{"name":"New Rule","trigger_event":"on_import","conditions":[{"field":"has_gps","op":"eq","value":true}],"actions":[{"action":"add_tag","params":{"tag_id":"%s"}}]}`, tagID),
		"update_automation_rule":              q(`{"rule_id":"%s","fields":{"name":"Neu","is_active":false}}`, rule.ID),
		"delete_automation_rule":              q(`{"rule_id":"%s"}`, rule.ID),
		"enable_automation_rule":              q(`{"rule_id":"%s"}`, rule.ID),
		"disable_automation_rule":             q(`{"rule_id":"%s"}`, rule.ID),
		"apply_automation_rule_retroactively": q(`{"rule_id":"%s"}`, rule.ID),
		"start_recompute_activities":          q(`{"activity_ids":["%s"]}`, activityID),
		"save_planned_route":                  routeArgs,
		"create_gear":                         q(`{"name":"New Bike","gear_type":"bike","components":[{"name":"Chain","type":"chain"}]}`),
		"update_gear_metadata":                q(`{"gear_id":"%s","fields":{"brand":"Acme","notes":"n"}}`, fx.gearID),
		"retire_gear":                         q(`{"gear_id":"%s"}`, fx.gearID),
		"set_activity_gear":                   q(`{"activity_id":"%s","gear_id":"%s","role_key":"primary"}`, activityID, fx.gearID),
		"add_gear_component":                  q(`{"gear_id":"%s","name":"Cassette","type":"cassette"}`, fx.gearID),
		"update_gear_component_status":        q(`{"component_id":"%s","status":"stored"}`, componentID),
		"record_gear_service_event":           q(`{"component_id":"%s","performed_at":"2026-05-13","description":"Cleaned"}`, componentID),
		"create_chain_rotation":               q(`{"gear_id":"%s","name":"Rotation","component_ids":["%s","%s"]}`, fx.gearID, componentID, componentB),
		"update_gear_default_predicates":      q(`{"gear_id":"%s","predicates":[{"sport_type":"cycling"}]}`, fx.gearID),
		"batch_set_activity_gear":             q(`{"gear_id":"%s","role_key":"primary","activity_ids":["%s"]}`, fx.gearID, activityID),
		"record_health_metric":                q(`{"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":82.4}`),
		"create_routing_profile_variant":      q(`{"base_profile_key":"%s","changes":{"forest_bonus":0.8},"name":"Summary Variant"}`, profile.ID),
	}

	reg := NewRegistry()
	RegisterAll(reg)
	deps := &Deps{DB: fx.db, Readonly: fx.pool, Access: grantedAccess(writeToolNames(reg)...)}
	envelope := NewExecutionEnvelope(reg, deps).withServices(ctx, fx.userID)
	deps = envelope.Deps
	for _, tool := range writeToolsSorted(reg) {
		t.Run(tool.Name, func(t *testing.T) {
			args, ok := examples[tool.Name]
			if !ok {
				t.Fatalf("no example arguments for write tool %s; add them to this test", tool.Name)
			}
			want := slices.Clone(tool.SummaryParams)
			// This fixture assigns gear to an untitled activity. Its two extra
			// values localize the existing activity placeholder.
			if tool.Name == "set_activity_gear" {
				want = append(want, "activity_sport", "activity_date")
			}
			sort.Strings(want)

			check := func(origin, text string, params map[string]any) {
				t.Helper()
				if text == "" {
					t.Errorf("%s: empty summary text", origin)
				}
				if strings.Contains(text, "{{") {
					t.Errorf("%s: fallback text %q must be plain text", origin, text)
				}
				got := make([]string, 0, len(params))
				for k := range params {
					got = append(got, k)
				}
				sort.Strings(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s: params %v, declared %v (text %q)", origin, got, want, text)
				}
			}

			summary, err := tool.SummaryForUser(ctx, deps, fx.userID, args)
			if err != nil {
				t.Fatalf("SummaryForUser: %v", err)
			}
			check("SummaryForUser", summary.Text, summary.Params)

			req := ConfirmableActionRequest{UserID: fx.userID, SessionID: uuid.NewString(), ToolName: tool.Name, Args: args}
			prepare := func() (*PreparedWrite, error) { return envelope.prepareWritePayload(ctx, tool, req) }
			if tool.Bound != nil && tool.Bound.Prepare != nil {
				prepare = func() (*PreparedWrite, error) {
					prepared, _, err := envelope.boundPayload(ctx, tool, req)
					return prepared, err
				}
				// The example is the prepared form, a request names a preview.
				var fields map[string]any
				_ = json.Unmarshal(args, &fields)
				fields["selection_ref"] = previewRef(t, deps, fx.userID, req.SessionID, fmt.Sprintf(`{"activity_ids":["%s"]}`, fields["activity_ids"].([]any)[0]))
				delete(fields, "activity_ids")
				delete(fields, "tag_id")
				req.Args, _ = json.Marshal(fields)
			}
			prepared, err := prepare()
			if err != nil {
				t.Fatalf("prepareWritePayload: %v", err)
			}
			check("prepared write", prepared.Summary, prepared.SummaryParams)
			if tool.PrepareWrite != nil {
				direct, err := tool.PrepareWrite(ctx, deps, fx.userID, args)
				if err != nil {
					t.Fatalf("PrepareWrite: %v", err)
				}
				if direct != nil && direct.Summary != "" {
					check("PrepareWrite", direct.Summary, direct.SummaryParams)
				}
			}
		})
	}
}

func savedRouteExampleArgs(t *testing.T, db *database.DB, userID string) json.RawMessage {
	t.Helper()
	deps := (&ExecutionEnvelope{Deps: &Deps{DB: db}}).withServices(t.Context(), userID).Deps
	geometry := `{"type":"LineString","coordinates":[[7,47],[7.1,47.1]]}`
	result := map[string]any{
		"type": "FeatureCollection",
		"features": []any{map[string]any{
			"type": "Feature",
			"geometry": map[string]any{
				"type":        "LineString",
				"coordinates": []any{[]any{7.0, 47.0}, []any{7.1, 47.1}},
			},
			"properties": map[string]any{},
		}},
	}
	attachRoutePreview(deps, userID, result, "hiking-mountain", "hiking-mountain", "test:1")
	token, _ := result["route_preview_token"].(string)
	if token == "" {
		t.Fatal("route preview token missing")
	}
	raw, err := json.Marshal(map[string]any{
		"preview_token":    token,
		"name":             "Summary Route",
		"sport_type":       "hiking",
		"profile":          "hiking-mountain",
		"geometry_geojson": geometry,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var summaryPlaceholder = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)[^}]*\}\}`)

// writeSummaryVariantSpecs describes write tools where writeSummary.ts consumes
// raw numeric impact params to select or format variant templates instead of
// interpolating them directly in the base `summary` template.
type writeSummaryVariantSpec struct {
	baseExcludedParams []string
	variants           map[string][]string
}

var writeSummaryVariants = map[string]writeSummaryVariantSpec{
	"tag_activity": {
		baseExcludedParams: []string{"count", "affected", "unchanged"},
	},
	"bulk_tag_activities": {
		baseExcludedParams: []string{"affected", "unchanged"},
		variants:           map[string][]string{"summaryWithCounts": {"action", "affected", "count", "tag", "unchanged"}},
	},
	"delete_tag": {
		variants: map[string][]string{
			"summaryLegacy":    {"assignments", "removals", "routes", "tag", "zone"},
			"summaryWithRules": {"assignments", "count", "removals", "routes", "tag", "zone"},
		},
	},
	"merge_tags": {
		baseExcludedParams: []string{"already_present_assignments", "assignments", "discarded_assignments", "routes", "rules", "transferable_assignments", "zone_effect"},
		variants: map[string][]string{
			"summaryWithImpact":            {"already_present_assignments", "assignments", "discarded_assignments", "routes", "rules", "source", "target", "transferable_assignments", "zone_effect"},
			"summaryWithRules":             {"rulesText", "source", "target"},
			"summaryWithDiscarded":         {"discardedText", "source", "target"},
			"summaryWithRulesAndDiscarded": {"discardedText", "rulesText", "source", "target"},
		},
	},
}

// TestWriteSummaryTranslations requires, for every write tool and interface
// language, a translation chatPage.confirm.tools.<tool>.summary whose
// {{placeholders}} match the declared summary params (accounting for variant
// templates selected by writeSummary.ts). The write tools live in this package,
// which the agent package cannot import, so this check cannot sit next to
// TestAgentCodesHaveTranslations.
func TestWriteSummaryTranslations(t *testing.T) {
	table := writeSummaryParamNames()
	for _, locale := range model.SupportedUserLocales {
		t.Run(locale, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../../../../frontend/src/i18n/locales", locale+".json"))
			if err != nil {
				t.Fatalf("read locale: %v", err)
			}
			var catalog struct {
				ChatPage struct {
					Confirm struct {
						Tools map[string]map[string]json.RawMessage `json:"tools"`
					} `json:"confirm"`
				} `json:"chatPage"`
			}
			if err := json.Unmarshal(raw, &catalog); err != nil {
				t.Fatalf("parse locale: %v", err)
			}
			tools := catalog.ChatPage.Confirm.Tools
			names := make([]string, 0, len(table))
			for name := range table {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				params := table[name]
				entry, ok := tools[name]
				base, hasBase := summaryText(entry["summary"])
				if !ok || !hasBase {
					t.Errorf("chatPage.confirm.tools.%s.summary missing", name)
					continue
				}
				baseParams := params
				if spec, hasVariants := writeSummaryVariants[name]; hasVariants {
					baseParams = slices.DeleteFunc(slices.Clone(params), func(p string) bool {
						return slices.Contains(spec.baseExcludedParams, p)
					})
					variantNames := make([]string, 0, len(spec.variants))
					for vk := range spec.variants {
						variantNames = append(variantNames, vk)
					}
					sort.Strings(variantNames)
					for _, vk := range variantNames {
						vParams := spec.variants[vk]
						vText, hasVariant := summaryText(entry[vk])
						if !hasVariant {
							t.Errorf("chatPage.confirm.tools.%s.%s missing", name, vk)
							continue
						}
						checkSummaryPlaceholders(t, "chatPage.confirm.tools."+name+"."+vk, vText, vParams)
						for _, suffix := range summaryPluralSuffixes {
							rawPlural, present := entry[vk+suffix]
							if !present {
								continue
							}
							text, ok := summaryText(rawPlural)
							if !ok {
								t.Errorf("chatPage.confirm.tools.%s.%s%s is empty or not a string", name, vk, suffix)
								continue
							}
							checkSummaryPlaceholders(t, "chatPage.confirm.tools."+name+"."+vk+suffix, text, vParams)
						}
					}
				}
				checkSummaryPlaceholders(t, "chatPage.confirm.tools."+name+".summary", base, baseParams)
				for _, suffix := range summaryPluralSuffixes {
					raw, present := entry["summary"+suffix]
					if !present {
						continue
					}
					text, ok := summaryText(raw)
					if !ok {
						t.Errorf("chatPage.confirm.tools.%s.summary%s is empty or not a string", name, suffix)
						continue
					}
					checkSummaryPlaceholders(t, "chatPage.confirm.tools."+name+".summary"+suffix, text, baseParams)
				}
			}
		})
	}
}

var summaryPluralSuffixes = []string{"_zero", "_one", "_two", "_few", "_many", "_other"}

func summaryText(raw json.RawMessage) (string, bool) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil || strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}

func checkSummaryPlaceholders(t *testing.T, key, text string, params []string) {
	t.Helper()
	used := map[string]bool{}
	for _, m := range summaryPlaceholder.FindAllStringSubmatch(text, -1) {
		used[m[1]] = true
	}
	for p := range used {
		if !slices.Contains(params, p) {
			t.Errorf("%s uses {{%s}}, which is not sent (sent: %v)", key, p, params)
		}
	}
	for _, p := range params {
		if !used[p] {
			t.Errorf("%s does not use {{%s}}", key, p)
		}
	}
}

// summaryEnumSchemaProperty names the input-schema property behind each
// enum-translated summary param that the tool echoes from its arguments. The
// params kind and zone are derived in code (create_tag: plain,
// delete_tag: none/one) and listed in summaryEnumDerivedValues instead.
var summaryEnumSchemaProperty = map[string]string{
	"action": "mode",
	"status": "status",
	"metric": "metric_kind",
}

var summaryEnumDerivedValues = map[string][]string{
	"kind": {"plain"},
	"zone": {"none", "one"},
}

var enumParamsDeclaration = regexp.MustCompile(`ENUM_PARAMS\s*=\s*\[([^\]]*)\]`)

// frontendEnumParams reads ENUM_PARAMS from writeSummary.ts so this test
// covers exactly the params the frontend translates.
func frontendEnumParams(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../../../../frontend/src/components/chat/writeSummary.ts")
	if err != nil {
		t.Fatalf("read writeSummary.ts: %v", err)
	}
	m := enumParamsDeclaration.FindSubmatch(raw)
	if m == nil {
		t.Fatal("ENUM_PARAMS not found in writeSummary.ts")
	}
	var params []string
	for part := range strings.SplitSeq(string(m[1]), ",") {
		part = strings.Trim(strings.TrimSpace(part), "'\"")
		if part != "" {
			params = append(params, part)
		}
	}
	if len(params) == 0 {
		t.Fatal("ENUM_PARAMS is empty")
	}
	return params
}

// TestWriteSummaryEnumValueTranslations requires a translation
// chatPage.confirm.summaryValues.<param>.<value> in every interface language
// for each value an enum summary param can take.
func TestWriteSummaryEnumValueTranslations(t *testing.T) {
	enumParams := frontendEnumParams(t)
	values := map[string]map[string]bool{}
	add := func(param string, vals ...string) {
		if values[param] == nil {
			values[param] = map[string]bool{}
		}
		for _, v := range vals {
			values[param][v] = true
		}
	}
	for param, vals := range summaryEnumDerivedValues {
		add(param, vals...)
	}
	reg := NewRegistry()
	RegisterAll(reg)
	for _, tool := range writeToolsSorted(reg) {
		var schema struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: parse input schema: %v", tool.Name, err)
		}
		for _, param := range tool.SummaryParams {
			if !slices.Contains(enumParams, param) {
				continue
			}
			if _, derived := summaryEnumDerivedValues[param]; derived {
				continue
			}
			prop, ok := summaryEnumSchemaProperty[param]
			if !ok {
				t.Errorf("%s: enum summary param %q has no entry in summaryEnumSchemaProperty or summaryEnumDerivedValues", tool.Name, param)
				continue
			}
			enum := schema.Properties[prop].Enum
			if len(enum) == 0 {
				t.Errorf("%s: schema property %q for summary param %q is not an enum", tool.Name, prop, param)
				continue
			}
			add(param, enum...)
		}
	}
	for param := range summaryEnumSchemaProperty {
		if !slices.Contains(enumParams, param) {
			t.Errorf("summaryEnumSchemaProperty lists %q, which is not in ENUM_PARAMS", param)
		}
	}
	for param := range summaryEnumDerivedValues {
		if !slices.Contains(enumParams, param) {
			t.Errorf("summaryEnumDerivedValues lists %q, which is not in ENUM_PARAMS", param)
		}
	}
	for _, param := range enumParams {
		if len(values[param]) == 0 {
			t.Errorf("ENUM_PARAMS entry %q has no known values; no write tool declares it", param)
		}
	}
	for _, locale := range model.SupportedUserLocales {
		t.Run(locale, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../../../../frontend/src/i18n/locales", locale+".json"))
			if err != nil {
				t.Fatalf("read locale: %v", err)
			}
			var catalog struct {
				ChatPage struct {
					Confirm struct {
						SummaryValues map[string]json.RawMessage `json:"summaryValues"`
					} `json:"confirm"`
				} `json:"chatPage"`
			}
			if err := json.Unmarshal(raw, &catalog); err != nil {
				t.Fatalf("parse locale: %v", err)
			}
			for param, vals := range values {
				rawGroup, exists := catalog.ChatPage.Confirm.SummaryValues[param]
				if !exists {
					t.Errorf("chatPage.confirm.summaryValues.%s missing", param)
					continue
				}
				var group map[string]json.RawMessage
				if err := json.Unmarshal(rawGroup, &group); err != nil {
					t.Errorf("chatPage.confirm.summaryValues.%s: %v", param, err)
					continue
				}
				for value := range vals {
					_, ok := summaryText(group[value])
					if !ok {
						t.Errorf("chatPage.confirm.summaryValues.%s.%s missing or empty", param, value)
						continue
					}
				}
			}
			for _, flatKey := range []string{"mergeRules_zero", "mergeRules_one", "mergeRules_other", "mergeDiscarded_one", "mergeDiscarded_other"} {
				if _, ok := summaryText(catalog.ChatPage.Confirm.SummaryValues[flatKey]); !ok {
					t.Errorf("chatPage.confirm.summaryValues.%s missing or empty", flatKey)
				}
			}
		})
	}
}
