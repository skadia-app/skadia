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

// Tool is the whole description of a tool: what it does, which rights it
// needs, whose text it returns, what a write changes, which tools it depends
// on, and for whom it exists. Registering it adds nothing. testdata/tools.txt
// shows all tools for review.
type Tool struct {
	Name        string
	Description string
	// ExternalDescription replaces Description for external accesses, where
	// the tool works without references. Empty means the same text.
	ExternalDescription string
	InputSchema         json.RawMessage
	ExecuteRead         func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error)
	ExecutePreview      func(ctx context.Context, deps *PreviewExecutionDeps, userID string, args json.RawMessage) (any, error)
	PrepareWrite        func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error)
	ExecuteWrite        func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error)
	// RepeatsFinished lets a finished write answer a repeated call without
	// preparing it again, when what it was prepared from can be gone.
	RepeatsFinished func(finished, repeated json.RawMessage) bool
	// Workshop changes run with the account's equipment locked.
	Workshop bool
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
	// RunsAlone marks a tool that runs several queries at once or processes
	// a route. Calls from outside run one at a time in each process.
	RunsAlone bool
	// Timeout bounds a read or a direct operation including its preparation.
	Timeout       time.Duration
	ExternalRead  *ExternalReadRequirement
	ExternalWrite ExternalWritePolicy
	IsUserOwned   bool

	// Group sorts the tool into the directory. Required.
	Group ToolGroup
	// Audience says for whom the tool exists. Unset means every access.
	Audience             Audience
	RequiredCapabilities []string
	// Requires lists the tools loaded together with this tool (resolved
	// transitively), so that a model that loads one step of a workflow also
	// gets the steps it depends on.
	Requires []string
	// Preview marks a read that only proposes something, as opposed to
	// stating what is. AuditPreview implies it.
	Preview bool
	// Replay says whether the tool's results may be sent to the model again
	// in later turns of the session.
	Replay ReplayPolicy
	// Impact classifies a write tool for write-trust levels. Required for
	// writes.
	Impact Impact
	// ForeignText says whether results can carry third-party text. Required;
	// use ResultForeignText to read.
	ForeignText ForeignText
	// ForeignTextFor optionally narrows ForeignText per call.
	ForeignTextFor func(args json.RawMessage) ForeignText
	// Rights declares the data areas the tool needs. Required.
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
	// Parsed files are carried only within the call, never in the arguments or log.
	imports *importBatch
	// account is set if the account itself has to work on the change too.
	account accountWork
	// Additional scopes used by the final change, including data loaded during preparation.
	ExternalScopes []agent.ReadScope
	// ExternalApproval says that the user has to release this change if a
	// program outside of Skadia asked for it. The chat asks in any case.
	ExternalApproval bool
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
	imports *importBatch
	*Deps
	account          accountWork
	Tx               pgx.Tx
	workshop         *database.WorkshopWriter
	externalWorkshop bool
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
	// ApprovalPage returns the address at which the user approves the changes
	// of programs, or nothing if the installation does not know its own.
	ApprovalPage  func() string
	PrepareUpload func(context.Context, string) (any, error)
	KeepReceipt   KeepReceipt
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
	reg.Register(RecordReceiptTool())
	RegisterGeoTools(reg)
	RegisterHealthTools(reg)
	RegisterMiscWriteTools(reg)
	RegisterRouteTools(reg)
	RegisterRoutingProfileWriteTools(reg)
	RegisterActivityContextTools(reg)
	RegisterSegmentTools(reg)
	reg.Register(SearchPhotosByContentTool())
	reg.Register(RunSQLTool())
	reg.Register(describeSQLTool())
	RegisterTagTools(reg)
	RegisterRuleWriteTools(reg)
	RegisterRulePreviewTools(reg)
	reg.Register(AgentCapabilityManifestTool(reg))
	reg.Register(GetChangeStatusTool())
	reg.Register(prepareFileUploadTool())
	reg.Register(importStatusTool())
	reg.Register(importTool(false))
	reg.Register(importTool(true))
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
	if tool.RequiresAdmin || tool.Group == GroupOther || r.existsFor(tool, agent.Assistant()) != nil {
		return false
	}
	denied := r.checkRights(tool, decision{listing: true, rights: rights})
	return denied == nil || len(denied.Areas) == 0
}

// CapabilityManifest lists the tools of the assistant per group. Tools the user
// closed by switching off a data area are left out; write tools the user has
// not enabled are listed.
func (r *Registry) CapabilityManifest(rights agent.AccessRights, profile agent.ProfileResolution) []map[string]any {
	if r == nil {
		return nil
	}
	type areaEntry struct {
		ReadTools  []string
		WriteTools []string
		Limits     []string
	}
	areas := map[ToolGroup]*areaEntry{}
	for _, name := range r.sortedNames() {
		tool := r.tools[name]
		if !profile.OffersTool(agent.Assistant(), name) || !r.inManifest(tool, rights) {
			continue
		}
		entry := areas[tool.Group]
		if entry == nil {
			entry = &areaEntry{}
			areas[tool.Group] = entry
		}
		if tool.Permission == PermissionRead {
			entry.ReadTools = append(entry.ReadTools, name)
		} else {
			entry.WriteTools = append(entry.WriteTools, name)
		}
		for _, limit := range tool.limits() {
			if !stringInSlice(entry.Limits, limit) {
				entry.Limits = append(entry.Limits, limit)
			}
		}
	}
	out := make([]map[string]any, 0, len(areas))
	for _, group := range toolGroups {
		entry := areas[ToolGroup(group.Name)]
		if entry == nil {
			continue
		}
		out = append(out, map[string]any{
			"area":        group.Name,
			"description": group.Description,
			"read_tools":  entry.ReadTools,
			"write_tools": entry.WriteTools,
			"limits":      entry.Limits,
		})
	}
	return out
}

// limits names what bounds the calls of a tool.
func (t *Tool) limits() []string {
	var limits []string
	if t.Permission != PermissionRead {
		limits = append(limits, "Write tools require user-enabled permissions and per-action confirmation.")
	}
	if t.ExternalRead != nil {
		limits = append(limits, "External reads require the configured policy and quota to allow the request.")
	}
	if t.RateLimitPerHour > 0 {
		limits = append(limits, fmt.Sprintf("Rate-limited to %d calls per user and hour.", t.RateLimitPerHour))
	}
	return limits
}

func stringInSlice(values []string, want string) bool {
	return slices.Contains(values, want)
}

// descriptionFor returns the description an access gets.
func (t *Tool) descriptionFor(access agent.AccessRef) string {
	if access.IsExternal() && t.ExternalDescription != "" {
		return t.ExternalDescription
	}
	return t.Description
}

func (t *Tool) definition(access agent.AccessRef) llmwire.ToolDefinition {
	if err := validateSchema(t.Name, t.InputSchema); err != nil {
		panic(err)
	}
	return llmwire.ToolDefinition{
		Name:        t.Name,
		Description: t.descriptionFor(access),
		InputSchema: append(json.RawMessage(nil), t.inputFor(access)...),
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
