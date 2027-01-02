// Package settings provides a registry of all server-side configuration keys
// and a persistent store backed by the server_settings database table.
// Values may optionally be AES-256-GCM encrypted (Encrypted=true keys) and
// may be overridden by environment variables (EnvVar field).
package settings

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// KeyDef describes a single configurable setting.
type KeyDef struct {
	Key       string             // e.g. "smtp.host"
	EnvVar    string             // e.g. "SMTP_HOST"; empty = no env override
	Default   string             // value used when neither env nor DB row exists
	Encrypted bool               // true = AES-256-GCM at rest
	Group     string             // e.g. "smtp" — used for API grouping
	Validate  func(string) error // nil = no validation
	// LegacyEnvVars are older names of EnvVar, read in this order when
	// EnvVar is unset. They are plain variables without a _FILE variant. A
	// value set through one of them overrides and locks the setting like
	// EnvVar does, and an invalid one is treated like an invalid EnvVar.
	LegacyEnvVars []string
	// UnavailableDefault is used only when no database snapshot is available.
	// Permission grants must not be inferred from an unreadable settings table.
	UnavailableDefault string
}

// piiBlacklistForSchemas is a copy of shadowfs.piiBlacklistVariables kept here
// to avoid an import cycle (settings ↛ shadowfs). Keep in sync with shadowfs/pii.go.
// NIT #41: used by defaultSchemaValidate to reject PII variables in stored schemas.
// CI guard: shadowfs/pii_sync_test.go (R2 MED #4) compares this list against
// shadowfs.PIIBlacklistForTest() and fails if they drift.
var piiBlacklistForSchemas = []string{
	"bio",
	"comment",
	"description",
	"hr_avg",
	"message",
	"notes",
	"power_avg",
	"tags",
}

// PIIBlacklistForTest exposes piiBlacklistForSchemas for cross-package sync tests.
// Do NOT use in production code. Named *ForTest to make intent explicit.
// See shadowfs/pii_sync_test.go for the CI guard (R2 MED #4).
func PIIBlacklistForTest() []string {
	out := make([]string, len(piiBlacklistForSchemas))
	copy(out, piiBlacklistForSchemas)
	return out
}

// defaultSchemaValidate is the Validate function shared by all library.default_schema.*
// KeyDefs. An empty value is always valid (renderer built-in default applies).
func defaultSchemaValidate(v string) error {
	if v == "" {
		return nil
	}
	for _, pii := range piiBlacklistForSchemas {
		if strings.Contains(v, "{"+pii+"}") {
			return fmt.Errorf("schema must not contain PII variable {%s}", pii)
		}
	}
	return nil
}

func positiveInt64(key string) func(string) error {
	return func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return fmt.Errorf("%s must be a positive integer, got %q", key, v)
		}
		return nil
	}
}

func nonNegativeInt64(key string) func(string) error {
	return func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("%s must be a non-negative integer, got %q", key, v)
		}
		return nil
	}
}

// Bounds of the setting geodata.max_bbox_sq_deg, the largest rectangle area
// in square degrees. The default equals geodata.DefaultMaxBBoxSqDeg (the
// geodata package imports this one, so it cannot be referenced here; a
// handler test pins both). The minimum is the smallest rectangle the
// constraints allow (0.05° × 0.05°). The maximum (20° × 20°) keeps the source
// choice and the extract of one rectangle to a few dozen catalogue files; the
// whole range of rectangles (360° × 170°) would mean hundreds.
const (
	GeodataMaxBBoxSqDegKey     = "geodata.max_bbox_sq_deg"
	DefaultGeodataMaxBBoxSqDeg = "25"
	MinGeodataMaxBBoxSqDeg     = 0.0025
	MaxGeodataMaxBBoxSqDeg     = 400.0
)

// ParseGeodataMaxBBoxSqDeg parses and validates a geodata.max_bbox_sq_deg
// value: a decimal number within [MinGeodataMaxBBoxSqDeg,
// MaxGeodataMaxBBoxSqDeg].
func ParseGeodataMaxBBoxSqDeg(v string) (float64, error) {
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(n) || n < MinGeodataMaxBBoxSqDeg || n > MaxGeodataMaxBBoxSqDeg {
		return 0, fmt.Errorf("geodata.max_bbox_sq_deg must be a number from %g to %g, got %q",
			MinGeodataMaxBBoxSqDeg, MaxGeodataMaxBBoxSqDeg, v)
	}
	return n, nil
}

// SpeechModelKey names the setting for the model that recognizes dictation.
const (
	SpeechModelKey = "speech.model"
	SpeechModelOff = "off"
)

// SpeechModels are the models an admin can choose, as the ML service names them.
var SpeechModels = []string{"nano", "large"}

// MaintenanceWindow is the value of the tasks.maintenance_window setting:
// geodata work that no admin requested starts only between Start and End
// (local times "HH:MM" in the tasks.timezone zone) while Enabled is set.
type MaintenanceWindow struct {
	Enabled bool   `json:"enabled"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

// DefaultMaintenanceWindow is the stored default of tasks.maintenance_window.
const DefaultMaintenanceWindow = `{"enabled":false,"start":"00:00","end":"06:00"}`

// ParseMaintenanceWindow parses and validates a tasks.maintenance_window
// value. Start and end must be distinct "HH:MM" times; an end before the
// start spans midnight.
func ParseMaintenanceWindow(v string) (MaintenanceWindow, error) {
	var w MaintenanceWindow
	dec := json.NewDecoder(strings.NewReader(v))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return w, fmt.Errorf("tasks.maintenance_window must be JSON {enabled,start,end}: %v", err)
	}
	for _, s := range []string{w.Start, w.End} {
		if _, err := time.Parse("15:04", s); err != nil {
			return w, fmt.Errorf("tasks.maintenance_window times must be HH:MM, got %q", s)
		}
	}
	if w.Start == w.End {
		return w, fmt.Errorf("tasks.maintenance_window start and end must differ")
	}
	return w, nil
}

// GeodataFeatureKeys lists the features of a geodata area (geodata.AllFeatures,
// kept in sync by a test there; duplicated here to avoid an import cycle).
var GeodataFeatureKeys = []string{"osm_data", "elevation", "routing_brouter", "routing_badrouter", "coverage", "offline_map"}

// GeodataDefaults is the value of the geodata.defaults setting: the features
// and the automatic-update switch the dialog preselects for a new area.
// Consumers restrict Features to the features this server offers.
type GeodataDefaults struct {
	Features   []string `json:"features"`
	AutoUpdate bool     `json:"auto_update"`
}

// DefaultGeodataDefaults is the stored default of geodata.defaults: every
// feature except offline_map (a new area gets no offline map unless an admin
// makes it part of the server standard), automatic updates on.
const DefaultGeodataDefaults = `{"features":["osm_data","elevation","routing_brouter","routing_badrouter","coverage"],"auto_update":true}`

// ParseGeodataDefaults parses and validates a geodata.defaults value: both
// fields present, at least one feature, only known features, none twice.
func ParseGeodataDefaults(v string) (GeodataDefaults, error) {
	var raw struct {
		Features   []string `json:"features"`
		AutoUpdate *bool    `json:"auto_update"`
	}
	dec := json.NewDecoder(strings.NewReader(v))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return GeodataDefaults{}, fmt.Errorf("geodata.defaults must be JSON {features,auto_update}: %v", err)
	}
	if raw.AutoUpdate == nil {
		return GeodataDefaults{}, fmt.Errorf("geodata.defaults: auto_update is required")
	}
	if len(raw.Features) == 0 {
		return GeodataDefaults{}, fmt.Errorf("geodata.defaults: features must name at least one feature")
	}
	seen := make(map[string]bool, len(raw.Features))
	for _, f := range raw.Features {
		if !slices.Contains(GeodataFeatureKeys, f) {
			return GeodataDefaults{}, fmt.Errorf("geodata.defaults: unknown feature %q", f)
		}
		if seen[f] {
			return GeodataDefaults{}, fmt.Errorf("geodata.defaults: feature %q named twice", f)
		}
		seen[f] = true
	}
	return GeodataDefaults{Features: raw.Features, AutoUpdate: *raw.AutoUpdate}, nil
}

// Settings of the offline map (geodata.offline_map). The refresh age is the
// age of the oldest build among the cells of areas with automatic updates
// that starts an automatic move of the whole map to a newer build; the move
// budget bounds the download bytes one run may spend beyond the overview and
// the cells of an admin change or an area update, which are always built
// (0 = no bound; not applied while an admin asked for a move).
const (
	GeodataOfflineRefreshDaysKey     = "geodata.offline_refresh_days"
	DefaultGeodataOfflineRefreshDays = "30"
	MinGeodataOfflineRefreshDays     = 7
	MaxGeodataOfflineRefreshDays     = 365

	GeodataOfflineMoveBudgetGBKey     = "geodata.offline_move_budget_gb"
	DefaultGeodataOfflineMoveBudgetGB = "20"
	MaxGeodataOfflineMoveBudgetGB     = 100000
)

// ParseGeodataOfflineRefreshDays parses and validates a
// geodata.offline_refresh_days value: an integer within
// [MinGeodataOfflineRefreshDays, MaxGeodataOfflineRefreshDays].
func ParseGeodataOfflineRefreshDays(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < MinGeodataOfflineRefreshDays || n > MaxGeodataOfflineRefreshDays {
		return 0, fmt.Errorf("%s must be an integer from %d to %d, got %q", GeodataOfflineRefreshDaysKey,
			MinGeodataOfflineRefreshDays, MaxGeodataOfflineRefreshDays, v)
	}
	return n, nil
}

// ParseGeodataOfflineMoveBudgetGB parses and validates a
// geodata.offline_move_budget_gb value: an integer within
// [0, MaxGeodataOfflineMoveBudgetGB]; 0 means no bound.
func ParseGeodataOfflineMoveBudgetGB(v string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n < 0 || n > MaxGeodataOfflineMoveBudgetGB {
		return 0, fmt.Errorf("%s must be an integer from 0 to %d, got %q", GeodataOfflineMoveBudgetGBKey,
			MaxGeodataOfflineMoveBudgetGB, v)
	}
	return n, nil
}

// WorkshopAutoTakeoverKey lets the background job switch accounts to the
// dated workshop history (default "true"). "false" stops further switches;
// accounts already switched stay switched.
const WorkshopAutoTakeoverKey = "workshop.auto_takeover"

// GeodataRequestsEnabledKey switches area requests on: users may ask the
// admins for an area only while it is "true" (default "false").
const GeodataRequestsEnabledKey = "geodata.requests_enabled"

// Settings of the derived geodata: when coverage, routing tiles and segments
// follow map data updates, and where segments come from.
const (
	GeodataDerivedRebuildKey = "geodata.derived_rebuild"
	GeodataBRouterModeKey    = "geodata.brouter_mode"
)

// Values of geodata.derived_rebuild.
const (
	DerivedRebuildManual      = "manual"       // only the admin action rebuilds outdated cells
	DerivedRebuildMonthly     = "monthly"      // the monthly built-in task rebuilds outdated cells
	DerivedRebuildWithUpdates = "with_updates" // a refresh pass continues with the outdated cells
)

// Values of geodata.brouter_mode.
const (
	BRouterModeDownload = "download" // segments come from upstream
	BRouterModeBuild    = "build"    // segments are built from the areas' map data
)

// OfferedDerivedRebuild lists the values of geodata.derived_rebuild this
// version offers, in display order. with_updates is offered because a weekly
// full cycle of the installed areas fits a maintenance night (6 h) with
// downloaded segments; with segments built here it does not (see
// GeodataPolicyExclusions). A value not listed is refused on write and read
// as the default.
var OfferedDerivedRebuild = []string{DerivedRebuildManual, DerivedRebuildMonthly, DerivedRebuildWithUpdates}

// OfferedBRouterModes lists the values of geodata.brouter_mode this version
// offers. build is offered because one 5° segment builds within the memory
// limit of the API container. build additionally needs the segment build
// capability; the geodata package checks it.
var OfferedBRouterModes = []string{BRouterModeDownload, BRouterModeBuild}

// GeodataPolicyPair is one combination of geodata.derived_rebuild and
// geodata.brouter_mode.
type GeodataPolicyPair struct {
	DerivedRebuild string `json:"derived_rebuild"`
	BRouterMode    string `json:"brouter_mode"`
}

// GeodataPolicyExclusions lists the combinations of two offered values this
// version does not offer together: with segments built here, the weekly full
// cycle of with_updates outlasts a maintenance night (6 h).
var GeodataPolicyExclusions = []GeodataPolicyPair{
	{DerivedRebuild: DerivedRebuildWithUpdates, BRouterMode: BRouterModeBuild},
}

// GeodataPolicyExcluded reports whether the combination of derivedRebuild
// and brouterMode is one of GeodataPolicyExclusions.
func GeodataPolicyExcluded(derivedRebuild, brouterMode string) bool {
	return slices.Contains(GeodataPolicyExclusions,
		GeodataPolicyPair{DerivedRebuild: derivedRebuild, BRouterMode: brouterMode})
}

// ParseGeodataDerivedRebuild validates a geodata.derived_rebuild value: one
// of OfferedDerivedRebuild.
func ParseGeodataDerivedRebuild(v string) (string, error) {
	if !slices.Contains(OfferedDerivedRebuild, v) {
		return "", fmt.Errorf("%s must be one of %s, got %q", GeodataDerivedRebuildKey,
			strings.Join(OfferedDerivedRebuild, ", "), v)
	}
	return v, nil
}

// ParseGeodataBRouterMode validates a geodata.brouter_mode value: one of
// OfferedBRouterModes.
func ParseGeodataBRouterMode(v string) (string, error) {
	if !slices.Contains(OfferedBRouterModes, v) {
		return "", fmt.Errorf("%s must be one of %s, got %q", GeodataBRouterModeKey,
			strings.Join(OfferedBRouterModes, ", "), v)
	}
	return v, nil
}

func boolString(key string) func(string) error {
	return func(v string) error {
		if v != "true" && v != "false" {
			return fmt.Errorf("%s must be 'true' or 'false', got %q", key, v)
		}
		return nil
	}
}

// AllKeys is the ordered list of every registered setting.
var AllKeys = []KeyDef{
	{
		Key: "smtp.host", EnvVar: "SMTP_HOST", Default: "", Encrypted: false, Group: "smtp",
	},
	{
		Key: "smtp.port", EnvVar: "SMTP_PORT", Default: "587", Encrypted: false, Group: "smtp",
		Validate: func(v string) error {
			port, err := strconv.Atoi(v)
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("smtp.port must be between 1 and 65535, got %q", v)
			}
			return nil
		},
	},
	{
		Key: "smtp.username", EnvVar: "SMTP_USERNAME", Default: "", Encrypted: false, Group: "smtp",
	},
	{
		Key: "smtp.password", EnvVar: "SMTP_PASSWORD", Default: "", Encrypted: true, Group: "smtp",
	},
	{
		Key: "smtp.from", EnvVar: "SMTP_FROM", Default: "", Encrypted: false, Group: "smtp",
	},
	{
		Key: "smtp.tls", EnvVar: "SMTP_TLS", Default: "starttls", Encrypted: false, Group: "smtp",
		Validate: func(v string) error {
			switch v {
			case "starttls", "ssl", "none":
				return nil
			default:
				return fmt.Errorf("smtp.tls must be one of starttls, ssl, none; got %q", v)
			}
		},
	},
	{
		// The password is readable on the network then, so an administrator has to choose it.
		// Without it, "none" with a user name sends nothing (parseSMTPDeliveryConfig).
		Key: "smtp.allow_unencrypted_auth", EnvVar: "SMTP_ALLOW_UNENCRYPTED_AUTH", Default: "false", Group: "smtp",
		Validate: boolString("smtp.allow_unencrypted_auth"),
	},
	{
		Key: "registration.mode", EnvVar: "REGISTRATION_MODE", Default: "invite", Encrypted: false, Group: "registration",
		Validate: func(v string) error {
			switch v {
			case "invite", "open", "approval":
				return nil
			default:
				return fmt.Errorf("registration.mode must be one of invite, open, approval; got %q", v)
			}
		},
	},
	{
		UnavailableDefault: "false",
		Key:                "auth.api_keys_enabled", EnvVar: "AUTH_API_KEYS_ENABLED", Default: "true", Encrypted: false, Group: "auth",
		Validate: func(v string) error {
			if v != "true" && v != "false" {
				return fmt.Errorf("auth.api_keys_enabled must be 'true' or 'false', got %q", v)
			}
			return nil
		},
	},
	{
		Key: "app.name", EnvVar: "APP_NAME", Default: "Skadia", Encrypted: false, Group: "app",
		Validate: func(v string) error {
			if v == "" {
				return fmt.Errorf("app.name must not be empty")
			}
			if len(v) > 100 {
				return fmt.Errorf("app.name must not exceed 100 characters")
			}
			return nil
		},
	},
	{
		Key: "app.url", EnvVar: "APP_URL", LegacyEnvVars: []string{"FRONTEND_URL"},
		Default: "http://localhost:5173", Encrypted: false, Group: "app",
		Validate: func(v string) error {
			if v == "" {
				return fmt.Errorf("app.url must not be empty")
			}
			if len(v) > 500 {
				return fmt.Errorf("app.url must not exceed 500 characters")
			}
			if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
				return fmt.Errorf("app.url must start with http:// or https://")
			}
			parsed, err := url.Parse(v)
			if err != nil || parsed.Hostname() == "" {
				return fmt.Errorf("app.url must be an absolute http:// or https:// URL with a hostname")
			}
			if strings.ContainsAny(v, "?#") {
				return fmt.Errorf("app.url must not contain a query or fragment")
			}
			if port := parsed.Port(); port != "" {
				n, err := strconv.Atoi(port)
				if err != nil || n < 1 || n > 65535 {
					return fmt.Errorf("app.url port must be between 1 and 65535")
				}
			} else if strings.HasSuffix(parsed.Host, ":") {
				return fmt.Errorf("app.url must not contain an empty port")
			}
			return nil
		},
	},
	{
		Key: "social.strava_client_id", EnvVar: "STRAVA_CLIENT_ID", Default: "", Encrypted: false, Group: "social",
	},
	{
		Key: "social.strava_client_secret", EnvVar: "STRAVA_CLIENT_SECRET", Default: "", Encrypted: true, Group: "social",
	},
	{
		Key: "social.google_client_id", EnvVar: "GOOGLE_CLIENT_ID", Default: "", Encrypted: false, Group: "social",
	},
	{
		Key: "social.google_client_secret", EnvVar: "GOOGLE_CLIENT_SECRET", Default: "", Encrypted: true, Group: "social",
	},
	{
		Key: "limits.max_upload_bytes", EnvVar: "MAX_UPLOAD_SIZE", Default: "52428800", Encrypted: false, Group: "limits",
		Validate: positiveInt64("limits.max_upload_bytes"),
	},
	{
		Key: "limits.max_user_storage_bytes", EnvVar: "MAX_USER_STORAGE_BYTES", Default: "53687091200", Encrypted: false, Group: "limits",
		Validate: nonNegativeInt64("limits.max_user_storage_bytes"),
	},
	{
		Key: "limits.max_activity_photos_per_activity", EnvVar: "MAX_ACTIVITY_PHOTOS_PER_ACTIVITY", Default: "100", Encrypted: false, Group: "limits",
		Validate: nonNegativeInt64("limits.max_activity_photos_per_activity"),
	},
	{
		Key: "limits.max_route_photos_per_route", EnvVar: "MAX_ROUTE_PHOTOS_PER_ROUTE", Default: "100", Encrypted: false, Group: "limits",
		Validate: nonNegativeInt64("limits.max_route_photos_per_route"),
	},
	{
		Key: keepVersionsKey, EnvVar: "LIBRARY_KEEP_VERSIONS", Default: "1", Encrypted: false, Group: "library",
		Validate: func(v string) error {
			if v != "-1" && v != "0" && v != "1" {
				return fmt.Errorf("library.keep_versions must be -1, 0, or 1")
			}
			return nil
		},
	},
	{
		Key: "library.sync_enabled", EnvVar: "LIBRARY_SYNC_ENABLED", Default: "false", Encrypted: false, Group: "library",
	},
	{
		Key: "library.sync_auto_import", EnvVar: "LIBRARY_SYNC_AUTO_IMPORT", Default: "false", Encrypted: false, Group: "library",
	},
	{
		Key: "hotfolder.mode", EnvVar: "HOTFOLDER_MODE", Default: "disabled", Encrypted: false, Group: "hotfolder",
		Validate: func(v string) error {
			switch v {
			case "disabled", "admin-only", "self-service":
				return nil
			default:
				return fmt.Errorf("hotfolder.mode must be one of disabled, admin-only, self-service; got %q", v)
			}
		},
	},
	{
		Key: "timescale.compression", EnvVar: "", Default: "false", Encrypted: false, Group: "timescale",
	},

	// ── Library settings (Spec 2026-04-24, admin-owned model) ──────────
	{
		Key: "library.user_can_edit_dir_name", EnvVar: "LIBRARY_USER_CAN_EDIT_DIR_NAME",
		Default: "false", Encrypted: false, Group: "library",
		Validate: func(v string) error {
			if v != "true" && v != "false" {
				return fmt.Errorf("library.user_can_edit_dir_name must be 'true' or 'false', got %q", v)
			}
			return nil
		},
	},
	{
		UnavailableDefault: "false",
		Key:                "library.user_can_edit_schemas", EnvVar: "LIBRARY_USER_CAN_EDIT_SCHEMAS",
		Default: "true", Encrypted: false, Group: "library",
		Validate: func(v string) error {
			if v != "true" && v != "false" {
				return fmt.Errorf("library.user_can_edit_schemas must be 'true' or 'false', got %q", v)
			}
			return nil
		},
	},
	{
		Key: "library.user_map_layer_limit", EnvVar: "LIBRARY_USER_MAP_LAYER_LIMIT",
		Default: "50", Encrypted: false, Group: "library",
		Validate: func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 10000 {
				return fmt.Errorf("library.user_map_layer_limit must be integer 1-10000, got %q", v)
			}
			return nil
		},
	},
	{
		Key: "library.user_map_layer_rate_limit_per_10min", EnvVar: "LIBRARY_USER_MAP_LAYER_RATE_LIMIT_PER_10MIN",
		Default: "60", Encrypted: false, Group: "library",
		Validate: func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 10000 {
				return fmt.Errorf("library.user_map_layer_rate_limit_per_10min must be integer 1-10000, got %q", v)
			}
			return nil
		},
	},
	// NIT #41: PII validation inline in KeyDef. We cannot import shadowfs here
	// (import cycle: shadowfs → settings → shadowfs). Instead we duplicate the
	// PII blacklist as a local slice. The canonical blacklist lives in
	// shadowfs/pii.go; keep both in sync when extending.
	//
	// An empty schema value is allowed and means "use renderer built-in default".
	{
		Key: "library.default_schema.activity", Default: "", Group: "library",
		// Default wird via ApplySeedsIfMissing aus renderer.DefaultSchema gesetzt.
		// Empty default triggert Fallback auf Renderer im Resolver.
		Validate: defaultSchemaValidate,
	},
	{
		Key:      "library.default_schema.media",
		Default:  "",
		Group:    "library",
		Validate: defaultSchemaValidate,
	},
	{
		Key:      "library.default_schema.document",
		Default:  "",
		Group:    "library",
		Validate: defaultSchemaValidate,
	},
	{
		Key:      "library.default_schema.health",
		Default:  "",
		Group:    "library",
		Validate: defaultSchemaValidate,
	},
	{
		Key:      "library.default_schema.route",
		Default:  "",
		Group:    "library",
		Validate: defaultSchemaValidate,
	},

	// ── Background job engine (central scheduling) ──────────────────────
	{
		Key: "tasks.timezone", Default: "UTC", Group: "tasks",
		Validate: func(v string) error {
			if v == "" {
				return fmt.Errorf("tasks.timezone must not be empty")
			}
			if _, err := timezone.Load(v); err != nil {
				return fmt.Errorf("tasks.timezone: %w", err)
			}
			return nil
		},
	},
	{
		Key: "tasks.maintenance_window", Default: DefaultMaintenanceWindow, Group: "tasks",
		Validate: func(v string) error {
			_, err := ParseMaintenanceWindow(v)
			return err
		},
	},
	{
		Key: "tasks.min_free_disk_gb", Default: "10", Group: "tasks",
		Validate: nonNegativeInt64("tasks.min_free_disk_gb"),
	},
	{
		Key: "tasks.database_on_data_volume", Default: "true", Group: "tasks",
		Validate: boolString("tasks.database_on_data_volume"),
	},
	{
		Key: "tasks.geodata_max_runtime_hours", Default: "24", Group: "tasks",
		Validate: func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 720 {
				return fmt.Errorf("tasks.geodata_max_runtime_hours must be integer 0-720, got %q", v)
			}
			return nil
		},
	},

	// ── Geodata areas ───────────────────────────────────────────────────
	{
		Key: "geodata.defaults", Default: DefaultGeodataDefaults, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataDefaults(v)
			return err
		},
	},
	{
		Key: GeodataMaxBBoxSqDegKey, Default: DefaultGeodataMaxBBoxSqDeg, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataMaxBBoxSqDeg(v)
			return err
		},
	},
	{
		Key: GeodataDerivedRebuildKey, Default: DerivedRebuildManual, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataDerivedRebuild(v)
			return err
		},
	},
	{
		Key: GeodataBRouterModeKey, Default: BRouterModeDownload, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataBRouterMode(v)
			return err
		},
	},
	{
		Key: GeodataOfflineRefreshDaysKey, Default: DefaultGeodataOfflineRefreshDays, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataOfflineRefreshDays(v)
			return err
		},
	},
	{
		Key: GeodataOfflineMoveBudgetGBKey, Default: DefaultGeodataOfflineMoveBudgetGB, Group: "geodata",
		Validate: func(v string) error {
			_, err := ParseGeodataOfflineMoveBudgetGB(v)
			return err
		},
	},
	{
		Key: GeodataRequestsEnabledKey, Default: "false", Group: "geodata",
		Validate: boolString(GeodataRequestsEnabledKey),
	},
	// A stored model that no longer exists counts as the default.
	{
		Key: SpeechModelKey, Default: SpeechModelOff, Group: "speech",
		Validate: func(v string) error {
			if v != SpeechModelOff && !slices.Contains(SpeechModels, v) {
				return fmt.Errorf("%s must be %s or one of %s, got %q", SpeechModelKey, SpeechModelOff, strings.Join(SpeechModels, ", "), v)
			}
			return nil
		},
	},
	{
		Key: WorkshopAutoTakeoverKey, EnvVar: "WORKSHOP_AUTO_TAKEOVER", Default: "true", Group: "workshop",
		// A switch is permanent, so none happens while the stored value is unknown.
		UnavailableDefault: "false",
		Validate:           boolString(WorkshopAutoTakeoverKey),
	},
}

// KeysByKey maps key strings to their KeyDef for O(1) lookup.
var KeysByKey map[string]KeyDef

// KeysByGroup maps group name to the ordered slice of KeyDefs in that group.
var KeysByGroup map[string][]KeyDef

func init() {
	KeysByKey = make(map[string]KeyDef, len(AllKeys))
	KeysByGroup = make(map[string][]KeyDef)

	for _, kd := range AllKeys {
		// F9 defense-in-depth: Key must start with "<Group>." so that GetAll()
		// can strip the group prefix for frontend consumption. A key that
		// doesn't match would silently pass through TrimPrefix and break
		// the frontend lookup.
		if !strings.HasPrefix(kd.Key, kd.Group+".") {
			panic(fmt.Sprintf("settings: key %q must start with group prefix %q.", kd.Key, kd.Group+"."))
		}
		KeysByKey[kd.Key] = kd
		KeysByGroup[kd.Group] = append(KeysByGroup[kd.Group], kd)
	}
}
