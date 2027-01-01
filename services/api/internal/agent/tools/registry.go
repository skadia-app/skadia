package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var ErrWriteToolRequiresEnvelope = errors.New("write tool requires execution envelope")

type Permission string

const (
	PermissionRead             Permission = "read"
	PermissionWriteSafe        Permission = "write_safe"
	PermissionWriteDestructive Permission = "write_destructive"
)

type AuditMode string

const (
	AuditNone    AuditMode = "none"
	AuditPreview AuditMode = "preview"
	AuditRead    AuditMode = "read"
	AuditWrite   AuditMode = "write"
)

var ModifierFilterParams = map[string]map[string]string{
	"is_electric": {
		"type":        "boolean",
		"description": "Filter E-Bike/electric activities: true = only electric, false = only non-electric",
	},
	"is_indoor": {
		"type":        "boolean",
		"description": "Filter indoor activities: true = only indoor, false = only outdoor/not indoor",
	},
	"is_virtual": {
		"type":        "boolean",
		"description": "Filter virtual/simulated activities: true = only virtual, false = only non-virtual",
	},
	"is_commute": {
		"type":        "boolean",
		"description": "Filter commute activities: true = only commute, false = only non-commute",
	},
}

type Tool struct {
	Name           string
	Description    string
	InputSchema    json.RawMessage
	ExecuteRead    func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error)
	ExecutePreview func(ctx context.Context, deps *PreviewExecutionDeps, userID string, args json.RawMessage) (any, error)
	PrepareWrite   func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error)
	ExecuteWrite   func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error)
	// RepeatsFinished lets a finished write answer a repeated call without
	// preparing it again, when what it was prepared from can be gone.
	RepeatsFinished func(finished, repeated json.RawMessage) bool
	// Bound ties a reserved call to its request, card and deadline.
	Bound *BoundWrite

	// StrictArgs marks a read tool that checks its arguments itself. It gets
	// them as they were sent, made-up consent included, and refuses them.
	StrictArgs bool
	// Input says how the tool answers arguments it cannot use.
	Input InputHelp

	Permission           Permission
	RequiresConfirmation bool
	AuditMode            AuditMode
	// SummaryForUser describes a write for the confirmation card. Text is an
	// English fallback; Params carry the variable parts so the frontend can
	// render chatPage.confirm.tools.<tool>.summary in the user's language.
	SummaryForUser func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error)
	// SummaryParams declares the exact {{placeholders}} in the translated
	// summary. An untitled activity also carries activity_sport and activity_date
	// to localize the activity placeholder before interpolation.
	SummaryParams []string
	// SummaryWithoutParams marks a write whose summary text has no variable
	// parts; SummaryParams is then empty.
	SummaryWithoutParams bool
	RequiresAdmin        bool
	// RateLimitPerHour applies per user and tool in the agent runtime.
	RateLimitPerHour int
	// Timeout bounds read-tool execution in the agent runtime.
	Timeout      time.Duration
	ExternalRead *ExternalReadRequirement
	IsUserOwned  bool

	Capability           *ToolCapability
	RequiredCapabilities []string
	// Requires lists tools loaded together with this tool (resolved
	// transitively). Register fills it from toolDependencies when unset.
	Requires []string
	// Replay says whether the tool's results may be sent to the model again
	// in later turns of the session.
	Replay ReplayPolicy
	// Impact classifies a write tool for write-trust levels. Register fills
	// it from toolImpacts when unset.
	Impact Impact
	// ForeignText says whether results can carry third-party text. Register
	// fills it from toolForeignText when unset; use ResultForeignText to read.
	ForeignText ForeignText
	// ForeignTextFor optionally narrows ForeignText per call. Register fills
	// it from toolForeignTextFor when unset.
	ForeignTextFor func(args json.RawMessage) ForeignText
	// Rights declares the data areas the tool needs. Register fills it from
	// toolRights when unset.
	Rights ToolRights
}

// ReplayPolicy controls whether a tool's results are replayed in later turns.
type ReplayPolicy string

const (
	// ReplayAllowed is the default: results are stored for replay.
	ReplayAllowed ReplayPolicy = ""
	// ReplayNever is for tools whose result content depends on a data-sharing
	// setting of the user. Their results are never stored for replay, so a
	// revoked setting takes effect in the next request.
	ReplayNever ReplayPolicy = "never"
)

type ToolCapability struct {
	Area              string
	PlannerSelectable bool
	Limits            []string
}

// WriteSummary is the confirmation summary of a write tool: an English
// fallback sentence plus the parameters of its translated form.
type WriteSummary struct {
	Text   string
	Params map[string]any
}

// openPendingCheck opens the reader of a check, before the entry of the call is
// reserved. Whoever needs both pools takes the reader first and then a
// connection of the application: nobody who holds one of those may wait for a
// reader, or the two could block each other. The check then runs under the lock
// of the entry and sees what is committed at that moment. done frees the reader.
type openPendingCheck func(context.Context) (check func(context.Context) error, done func(), err error)

type PreparedWrite struct {
	// checkPending checks current state before a new or pending confirmation.
	// Completed calls replay the result bound to their normalized arguments.
	checkPending openPendingCheck
	// ImmediateResult is set only for a newly completed, unchanged assignment.
	ImmediateResult      map[string]any
	RequireManualConfirm bool
	Summary              string
	SummaryParams        map[string]any
	Preview              any
	Args                 json.RawMessage
}

type WriteExecutionDeps struct {
	*Deps
	Tx pgx.Tx
	// Taken is what BoundWrite.Take removed for this change.
	Taken []byte
	// AfterCommit work runs on its own once the action is recorded as executed.
	// Its failures cannot change the outcome of the saved write.
	AfterCommit *[]func(context.Context)
	ruleJob     *ruleReservation
}

type PreviewExecutionDeps struct {
	Readonly *pgxpool.Pool
	SQLAgent *agent.SQLAgent
	rules    *rulePreviewReads // only for a rule preview
	// today is the account's current day, only for an activity selection.
	today func() (time.Time, error)
}

type Deps struct {
	services                 *readServices
	routeFiles               *routeFiles
	StartTagLocationBackfill func(ctx context.Context, userID, tagID string)

	DB                 *database.DB
	Readonly           *pgxpool.Pool
	ActivitySync       *activitysync.Reconciler
	ML                 *ml.Client
	BRouterURL         string
	BRouterSegmentsDir string
	BRouterProfilesDir string
	DEMDataDir         string
	RoutingGraphPath   string
	RoutingTilesDir    string
	CoverageBaseDir    string
	GeoSearchExternal  geosearch.ForwardSearcher
	GeoSearchPolicy    geosearch.ExternalPolicy
	GeoSearchCache     *geosearch.Cache
	GeoSearchQuota     *geosearch.Limiter
	RouteGoalSuggester RouteGoalSuggester
	// CoverageAtPoint reads raw coverage codes at a point; the bool is false
	// when no coverage grids are loaded.
	CoverageAtPoint func(ctx context.Context, layers []string, lat, lon float64) (map[string]int, bool)
	// Isochrone searches the routing graph this process has loaded right now.
	Isochrone func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error)
	LLM       *agent.LLMResolver
	SQLAgent  *agent.SQLAgent
	Audit     *agent.AuditWriter
	Confirm   *agent.ConfirmationManager
	// Access loads the rights of the access a request names. Without it the
	// assistant reads nothing but public data.
	Access             agent.AccessLoader
	CapabilityProvider func(context.Context) capabilities.Capabilities
}

type RouteGoalSuggester func(ctx context.Context, userID string, req RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error)

// RouteGoalSuggestionRequest asks for round trips from a start. Profile is the
// chosen profile itself, never its name.
type RouteGoalSuggestionRequest struct {
	StartLat           float64
	StartLng           float64
	TargetDistanceM    float64
	TargetAscentM      *float64
	AscentTolerancePct *float64
	SportType          string
	SubType            *string
	Profile            *database.RoutingProfile
	SurfaceTendency    string
	MaxSacScale        *int
	MaxMtbScale        *int
	Modifiers          sport.ModifierFilters
	MaxVariants        int
}

type RouteGoalSuggestionResponse struct {
	Variants          []map[string]any
	CoverageAvailable bool
	PartialSearch     bool
}

type Registry struct {
	tools map[string]*Tool
}

func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]*Tool)}
}

func RegisterAll(reg *Registry) {
	RegisterActivityTools(reg)
	RegisterDocumentTools(reg)
	RegisterEntityTools(reg)
	RegisterGearTools(reg)
	RegisterGeoTools(reg)
	RegisterHealthTools(reg)
	RegisterMiscWriteTools(reg)
	RegisterRouteTools(reg)
	RegisterRoutingProfileWriteTools(reg)
	RegisterActivityContextTools(reg)
	RegisterSegmentTools(reg)
	reg.Register(SearchPhotosByContentTool())
	reg.Register(RunSQLTool())
	RegisterTagTools(reg)
	RegisterRuleWriteTools(reg)
	RegisterRulePreviewTools(reg)
	reg.Register(AgentCapabilityManifestTool(reg))
}

func (r *Registry) Register(t *Tool) {
	if r.tools == nil {
		r.tools = make(map[string]*Tool)
	}
	if t == nil {
		panic("agent tool registry: cannot register nil tool")
	}
	if t.Name == "" {
		panic("agent tool registry: cannot register unnamed tool")
	}
	if t.Capability == nil {
		capability := inferToolCapability(t)
		t.Capability = &capability
	}
	if t.Requires == nil {
		t.Requires = slices.Clone(toolDependencies[t.Name])
	}
	if !t.Impact.Classified() && t.Permission != PermissionRead {
		if impact, ok := toolImpacts[t.Name]; ok {
			t.Impact = impact
		}
	}
	if t.ForeignText == "" {
		t.ForeignText = toolForeignText[t.Name]
	}
	if t.ForeignTextFor == nil {
		t.ForeignTextFor = toolForeignTextFor[t.Name]
	}
	if !t.Rights.Declared() {
		t.Rights = toolRights[t.Name]
	}
	r.tools[t.Name] = t
}

// adminRequiredError names the tool that only administrators can use.
type adminRequiredError string

func (e adminRequiredError) Error() string {
	return "admin privileges required for tool: " + string(e)
}

func (adminRequiredError) Is(err error) bool {
	return err == agent.ErrToolForbidden || err == agent.ErrToolNotForAccess
}

// requireAdminAccess enforces Tool.RequiresAdmin fail-closed across all tool
// execution entry points, verifying both the caller's admin flag and (when DB
// is wired) live users.is_admin state to guard against mid-session demotions.
func requireAdminAccess(ctx context.Context, deps *Deps, userID string, callerIsAdmin bool, tool *Tool) error {
	if tool == nil || !tool.RequiresAdmin {
		return nil
	}
	if !callerIsAdmin {
		return adminRequiredError(tool.Name)
	}
	if deps != nil && deps.DB != nil && deps.DB.Pool != nil {
		if _, err := uuid.Parse(userID); err != nil {
			return adminRequiredError(tool.Name)
		}
		var isAdmin bool
		err := deps.DB.Pool.QueryRow(ctx, `
			SELECT COALESCE(is_admin, false)
			FROM users
			WHERE id = $1::uuid AND is_active = true AND deleted_at IS NULL
		`, userID).Scan(&isAdmin)
		if err != nil || !isAdmin {
			return adminRequiredError(tool.Name)
		}
	}
	return nil
}

// Names returns all registered tool names in sorted order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	return r.sortedNames()
}

func (r *Registry) Get(name string) (*Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

func requireToolCapabilities(ctx context.Context, deps *Deps, tool *Tool) error {
	if reason, key := capabilityUnavailableReason(ctx, deps, tool.RequiredCapabilities...); reason != "" {
		return FeatureUnavailableError{Tool: tool.Name, Capability: key, Reason: reason}
	}
	return nil
}

// capabilityUnavailableReason returns the first capability the installation
// lacks and why. Both are empty when nothing is missing, or when no
// capabilities are reported at all.
func capabilityUnavailableReason(ctx context.Context, deps *Deps, keys ...string) (reason, key string) {
	if len(keys) == 0 || deps == nil || deps.CapabilityProvider == nil {
		return "", ""
	}
	caps := deps.CapabilityProvider(ctx)
	for _, key := range keys {
		state, ok := caps.Features[key]
		if !ok {
			return capabilities.ReasonNotConfigured, key
		}
		if !state.Configured {
			return cmp.Or(state.Reason, capabilities.ReasonNotConfigured), key
		}
		if !state.Available {
			return cmp.Or(state.Reason, capabilities.ReasonMissingArtifacts), key
		}
	}
	return "", ""
}

type FeatureUnavailableError struct {
	Tool       string
	Capability string
	Reason     string
}

func (e FeatureUnavailableError) Error() string {
	return fmt.Sprintf("feature_unavailable: tool %s requires %s: %s", e.Tool, e.Capability, e.Reason)
}

func (FeatureUnavailableError) Is(err error) bool { return err == agent.ErrFunctionUnavailable }

func (r *Registry) ValidateSchemas() error {
	for _, name := range r.sortedNames() {
		if err := validateSchema(name, r.tools[name].InputSchema); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) sortedNames() []string {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *Registry) inManifest(tool *Tool, rights agent.AccessRights) bool {
	if tool == nil || tool.RequiresAdmin || tool.Capability == nil || !tool.Capability.PlannerSelectable {
		return false
	}
	denied := r.checkRights(tool, decision{listing: true, rights: rights})
	return denied == nil || len(denied.Areas) == 0
}

// CapabilityManifest lists the tools per capability area. Tools the user
// closed by switching off a data area are left out; write tools the user has
// not enabled are listed.
func (r *Registry) CapabilityManifest(rights agent.AccessRights) []map[string]any {
	if r == nil {
		return nil
	}
	type areaEntry struct {
		Description string
		ReadTools   []string
		WriteTools  []string
		Limits      []string
	}
	areas := map[string]*areaEntry{}
	for _, name := range r.sortedNames() {
		tool := r.tools[name]
		if !r.inManifest(tool, rights) {
			continue
		}
		area := tool.Capability.Area
		if area == "" {
			area = "other"
		}
		entry := areas[area]
		if entry == nil {
			entry = &areaEntry{Description: capabilityAreaDescription(area)}
			areas[area] = entry
		}
		if tool.Permission == PermissionRead {
			entry.ReadTools = append(entry.ReadTools, name)
		} else {
			entry.WriteTools = append(entry.WriteTools, name)
		}
		for _, limit := range tool.Capability.Limits {
			if !stringInSlice(entry.Limits, limit) {
				entry.Limits = append(entry.Limits, limit)
			}
		}
	}
	order := []string{"activities", "routing", "segments", "gear", "documents_photos", "health_training", "automation_tags", "geo", "capabilities", "other"}
	out := make([]map[string]any, 0, len(areas))
	for _, area := range order {
		entry := areas[area]
		if entry == nil {
			continue
		}
		out = append(out, map[string]any{
			"area":        area,
			"description": entry.Description,
			"read_tools":  entry.ReadTools,
			"write_tools": entry.WriteTools,
			"limits":      entry.Limits,
		})
	}
	return out
}

func inferToolCapability(tool *Tool) ToolCapability {
	area := capabilityAreaForToolName(tool.Name)
	limits := []string(nil)
	if tool.Permission != PermissionRead {
		limits = append(limits, "Write tools require user-enabled permissions and per-action confirmation.")
	}
	if tool.ExternalRead != nil {
		limits = append(limits, "External reads require the configured policy and quota to allow the request.")
	}
	if tool.RateLimitPerHour > 0 {
		limits = append(limits, fmt.Sprintf("Rate-limited to %d calls per user and hour.", tool.RateLimitPerHour))
	}
	return ToolCapability{
		Area:              area,
		PlannerSelectable: area != "other",
		Limits:            limits,
	}
}

func capabilityAreaForToolName(name string) string {
	switch {
	case name == "get_agent_capability_manifest":
		return "capabilities"
	case strings.Contains(name, "route") || strings.Contains(name, "routing") || strings.Contains(name, "weather") || strings.Contains(name, "coverage") || name == "geocode_place" || name == "resolve_user_location" || name == "get_isochrone":
		return "routing"
	case strings.Contains(name, "segment"):
		return "segments"
	case strings.Contains(name, "gear") || strings.Contains(name, "maintenance") || name == "create_chain_rotation":
		return "gear"
	case strings.Contains(name, "document") || strings.Contains(name, "photo"):
		return "documents_photos"
	case strings.Contains(name, "health") || strings.Contains(name, "training") || strings.Contains(name, "analytics"):
		return "health_training"
	case strings.Contains(name, "tag") || strings.Contains(name, "automation_rule") || strings.Contains(name, "rule"):
		return "automation_tags"
	case strings.Contains(name, "geo") || strings.Contains(name, "poi") || strings.Contains(name, "trail") || strings.Contains(name, "terrain"):
		return "geo"
	case strings.Contains(name, "activity") || strings.Contains(name, "activities") || strings.Contains(name, "record") || strings.Contains(name, "period") || strings.Contains(name, "stats") || strings.Contains(name, "time_series") || name == "get_background_job_status":
		return "activities"
	default:
		return "other"
	}
}

// queryAreaDescription replaces the description of the area that holds the
// query tool while that tool is available.
const queryAreaDescription = "Read-only SQL queries and other registered tools."

func capabilityAreaDescription(area string) string {
	switch area {
	case "activities":
		return "Owned activity search, details, records, statistics, time series, comparisons, and activity selections."
	case "routing":
		return "Place resolution, air-line distance, route coverage diagnostics, route previews, goal route suggestions, terrain, and weather context."
	case "segments":
		return "Segment existence, efforts, records, and segment filters."
	case "gear":
		return "Gear lookup, stats, activity assignment, documents, components, service history, and maintenance status."
	case "documents_photos":
		return "Search extracted document text and photo content when the user has enabled those data surfaces."
	case "health_training":
		return "Health status, training load, analytics summaries, and trend-oriented aggregate reads."
	case "automation_tags":
		return "Tag and automation-rule management with previewed writes."
	case "geo":
		return "Stored geographic features and activity geographic context."
	case "capabilities":
		return "Assistant tool and service capability discovery."
	default:
		return "Other registered tools."
	}
}

func stringInSlice(values []string, want string) bool {
	return slices.Contains(values, want)
}

func (t *Tool) definition() llmwire.ToolDefinition {
	if err := validateSchema(t.Name, t.InputSchema); err != nil {
		panic(err)
	}
	return llmwire.ToolDefinition{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: append(json.RawMessage(nil), t.InputSchema...),
	}
}

func validateSchema(toolName string, schema json.RawMessage) error {
	if len(bytes.TrimSpace(schema)) == 0 {
		return fmt.Errorf("input schema for %s is empty", toolName)
	}
	var doc any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return fmt.Errorf("parse input schema for %s: %w", toolName, err)
	}
	compiler := jsonschema.NewCompiler()
	url := fmt.Sprintf("agent/tools/%s.schema.json", toolName)
	if err := compiler.AddResource(url, doc); err != nil {
		return fmt.Errorf("add input schema for %s: %w", toolName, err)
	}
	if _, err := compiler.Compile(url); err != nil {
		return fmt.Errorf("compile input schema for %s: %w", toolName, err)
	}
	return nil
}
