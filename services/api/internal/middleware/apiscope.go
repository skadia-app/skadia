package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Canonical API key scopes (12 total).
const (
	ScopeActivitiesUpload = "activities:upload"
	ScopeActivitiesRead   = "activities:read"
	ScopeActivitiesWrite  = "activities:write"
	ScopeHealthRead       = "health:read"
	ScopeHealthWrite      = "health:write"
	ScopeGearRead         = "gear:read"
	ScopeGearWrite        = "gear:write"
	ScopeRoutesRead       = "routes:read"
	ScopeRoutesWrite      = "routes:write"
	ScopeProfileRead      = "profile:read"
	ScopeAdminOps         = "admin:ops"
	ScopeAdminFull        = "admin:full"
)

// AllUserScopes lists the 10 non-admin scopes in canonical order.
var AllUserScopes = []string{
	ScopeActivitiesUpload,
	ScopeActivitiesRead,
	ScopeActivitiesWrite,
	ScopeHealthRead,
	ScopeHealthWrite,
	ScopeGearRead,
	ScopeGearWrite,
	ScopeRoutesRead,
	ScopeRoutesWrite,
	ScopeProfileRead,
}

// AllAdminScopes lists the 2 admin-only scopes in canonical order.
var AllAdminScopes = []string{
	ScopeAdminOps,
	ScopeAdminFull,
}

// AllAPIKeyScopes lists all 12 canonical scopes in deterministic order.
var AllAPIKeyScopes = []string{
	ScopeActivitiesUpload,
	ScopeActivitiesRead,
	ScopeActivitiesWrite,
	ScopeHealthRead,
	ScopeHealthWrite,
	ScopeGearRead,
	ScopeGearWrite,
	ScopeRoutesRead,
	ScopeRoutesWrite,
	ScopeProfileRead,
	ScopeAdminOps,
	ScopeAdminFull,
}

var canonicalScopeRank = func() map[string]int {
	m := make(map[string]int, len(AllAPIKeyScopes))
	for i, s := range AllAPIKeyScopes {
		m[s] = i
	}
	return m
}()

// IsValidAPIKeyScope reports whether s is a canonical API key scope.
func IsValidAPIKeyScope(s string) bool {
	_, ok := canonicalScopeRank[s]
	return ok
}

// IsAdminAPIKeyScope reports whether s is an admin-only scope.
func IsAdminAPIKeyScope(s string) bool {
	return s == ScopeAdminOps || s == ScopeAdminFull
}

// NormalizeAPIKeyScopes validates, deduplicates, and canonically orders a scope slice.
// Returns (nil, false) if empty or containing any unknown scope.
func NormalizeAPIKeyScopes(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if !IsValidAPIKeyScope(s) {
			return nil, false
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b string) int {
		return canonicalScopeRank[a] - canonicalScopeRank[b]
	})
	return out, true
}

// ScopesSatisfy reports whether grantedScopes satisfies at least one scope in
// requiredAnyOf, applying canonical scope implications:
//   - activities:write implies activities:upload
//   - admin:full implies admin:ops
func ScopesSatisfy(grantedScopes, requiredAnyOf []string) bool {
	for _, granted := range grantedScopes {
		for _, req := range requiredAnyOf {
			if granted == req {
				return true
			}
			if granted == ScopeActivitiesWrite && req == ScopeActivitiesUpload {
				return true
			}
			if granted == ScopeAdminFull && req == ScopeAdminOps {
				return true
			}
		}
	}
	return false
}

// RouteKey identifies an HTTP method + normalized chi route pattern.
type RouteKey struct {
	Method  string
	Pattern string
}

// ScopeRule defines the access control requirement for an allowlisted API-key route.
type ScopeRule struct {
	AnyOf []string
	// AllOf lists scopes a key needs in addition to one of AnyOf (each
	// with the implications of ScopesSatisfy).
	AllOf        []string
	IsAdminRoute bool
}

// SatisfiedBy reports whether grantedScopes meet the rule: one of AnyOf
// and every scope of AllOf.
func (r ScopeRule) SatisfiedBy(grantedScopes []string) bool {
	if !ScopesSatisfy(grantedScopes, r.AnyOf) {
		return false
	}
	for _, s := range r.AllOf {
		if !ScopesSatisfy(grantedScopes, []string{s}) {
			return false
		}
	}
	return true
}

// NormalizeChiPattern normalizes chi route patterns consistently across the
// allowlist table, chi.Walk registration, and runtime rctx.RoutePattern() lookups
// (strips trailing "/" except for "/" itself).
func NormalizeChiPattern(pattern string) string {
	if pattern == "" {
		return "/"
	}
	if len(pattern) > 1 && strings.HasSuffix(pattern, "/") {
		return strings.TrimRight(pattern, "/")
	}
	return pattern
}

// DefaultAPIScopePolicy builds the central, declarative, default-deny route-to-scope
// allowlist for API-key authenticated requests.
//
// Any route NOT present in this table returns 403 {"error":"scope_not_allowed"}
// for API-key callers (including /api/v1/auth/*, /metrics, GDPR downloads,
// /api/v1/files/{fileID}, chat, LLM user config, third-party importers,
// route publication/from-activity routes, shadow-fs, automation-rules, the
// user's schedules and runs of background jobs, etc.).
func DefaultAPIScopePolicy() map[RouteKey]ScopeRule {
	p := make(map[RouteKey]ScopeRule, 260)

	add := func(method, pattern string, rule ScopeRule) {
		p[RouteKey{Method: method, Pattern: NormalizeChiPattern(pattern)}] = rule
	}
	userScope := func(scope string) ScopeRule {
		return ScopeRule{AnyOf: []string{scope}, IsAdminRoute: false}
	}
	adminScope := func(scope string) ScopeRule {
		return ScopeRule{AnyOf: []string{scope}, IsAdminRoute: true}
	}

	// ── activities:upload (also satisfied by activities:write) ───────────────
	add(http.MethodPost, "/api/v1/activities/upload", userScope(ScopeActivitiesUpload))
	add(http.MethodPost, "/api/v1/activities/manual", userScope(ScopeActivitiesUpload))

	// ── activities:read ──────────────────────────────────────────────────────
	for _, path := range []string{
		"/api/v1/activities",
		"/api/v1/activities/sport-type-stats",
		"/api/v1/activities/latest-tour",
		"/api/v1/imports",
		"/api/v1/activities/{id}",
		"/api/v1/activities/{id}/streams",
		"/api/v1/activities/{id}/track",
		"/api/v1/activities/{id}/developer-fields",
		"/api/v1/activities/{id}/sensors",
		"/api/v1/activities/{id}/laps",
		"/api/v1/activities/{id}/splits",
		"/api/v1/activities/{id}/lengths",
		"/api/v1/activities/{id}/climbs",
		"/api/v1/activities/{id}/climb-pro",
		"/api/v1/activities/{id}/intervals",
		"/api/v1/activities/{id}/export",
		"/api/v1/activities/{id}/fusion-candidates",
		"/api/v1/activities/{id}/zone-distribution",
		"/api/v1/activities/{id}/children",
		"/api/v1/activities/{id}/combined-track",
		"/api/v1/activities/{id}/events",
		"/api/v1/activities/{id}/sets",
		"/api/v1/activities/{id}/jumps",
		"/api/v1/activities/{id}/hr-data",
		"/api/v1/activities/{id}/segment-laps",
		"/api/v1/activities/{id}/dive",
		"/api/v1/activities/{id}/best-efforts",
		"/api/v1/activities/{id}/geo-tags",
		"/api/v1/activities/{id}/track-summary",
		"/api/v1/activities/{id}/enrichment-status",
		"/api/v1/activities/{id}/value-check",
		"/api/v1/activities/{id}/value-check/status",
		"/api/v1/activities/{id}/value-check/open-parts",
		"/api/v1/activities/{id}/photos",
		"/api/v1/photos",
		"/api/v1/photos/search",
		"/api/v1/map/photos",
		"/api/v1/photos/{photoID}/thumb",
		"/api/v1/photos/{photoID}/full",
		"/api/v1/photos/{photoID}/preview",
		"/api/v1/tags",
		"/api/v1/tags/{id}/activities",
		"/api/v1/tags/{id}/cover",
		"/api/v1/stats/pmc",
		"/api/v1/stats/power-curve",
		"/api/v1/running-form/baseline",
		"/api/v1/running-form/trend",
		"/api/v1/recording-groups",
		"/api/v1/recording-groups/overview",
		"/api/v1/recording-groups/{id}",
		"/api/v1/recording-groups/{id}/members",
		"/api/v1/fusion-queue",
		"/api/v1/fusion-queue/cases",
		"/api/v1/summits/collection",
		"/api/v1/summits/tile-version",
		"/api/v1/summits/by-name/activities",
		"/api/v1/summits/{osm_id}/activities",
		"/api/v1/terra-incognita/coverage",
		"/api/v1/geo/visited-pois",
		"/api/v1/geo/area-map",
		"/api/v1/elevation/relief",
		// Analytics training / stats / insights read endpoints
		"/api/v1/analytics/pmc",
		"/api/v1/analytics/year-progression",
		"/api/v1/analytics/year-progression-rolling",
		"/api/v1/analytics/training-volume",
		"/api/v1/analytics/recent-training",
		"/api/v1/analytics/year-ridge",
		"/api/v1/analytics/zone-distribution",
		"/api/v1/analytics/personal-records",
		"/api/v1/analytics/lifetime-stats",
		"/api/v1/analytics/eddington",
		"/api/v1/analytics/distributions",
		"/api/v1/analytics/yearly-overview",
		"/api/v1/analytics/streaks",
		"/api/v1/analytics/insights/warnings",
		"/api/v1/analytics/insights/projection",
		"/api/v1/analytics/insights/clusters",
		"/api/v1/analytics/insights/correlations",
		"/api/v1/analytics/similar-routes",
		"/api/v1/analytics/changepoints",
		"/api/v1/analytics/features",
		"/api/v1/analytics/anomalies-v2",
		"/api/v1/analytics/correlations-v2",
	} {
		add(http.MethodGet, path, userScope(ScopeActivitiesRead))
	}
	add(http.MethodPost, "/api/v1/activities/track-previews", userScope(ScopeActivitiesRead))
	add(http.MethodPost, "/api/v1/activities/map-search", userScope(ScopeActivitiesRead))
	add(http.MethodPost, "/api/v1/activities/export-zip", userScope(ScopeActivitiesRead))
	add(http.MethodGet, "/api/v1/activities/recompute-status", userScope(ScopeActivitiesRead))

	// ── activities:write ─────────────────────────────────────────────────────
	add(http.MethodPatch, "/api/v1/activities/{id}", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/group", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}/group", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/re-enrich", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/recompute", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/recompute-all", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/activities/{id}/resolve-sport-conflict", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/correct-elevation", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/reset-elevation", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/correct-distance", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/reset-distance", userScope(ScopeActivitiesWrite))
	add(http.MethodPut, "/api/v1/activities/{id}/value-decisions/{metric}", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}/value-decisions/{metric}", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/value-decisions/{metric}/acknowledge", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/value-decisions/{metric}/revert", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}/value-decisions/{metric}/transition", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/activities/{id}/splits/{splitId}", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/gear-assignments", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}/gear-assignments/{assignmentID}", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/activities/{id}/photos", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/activities/{id}/photos/{photoID}", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/activities/{id}/photos/{photoID}", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/tags", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/tags/{id}", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/tags/{id}", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/tags/{id}/assign-activities", userScope(ScopeActivitiesWrite))
	add(http.MethodDelete, "/api/v1/tags/{id}/activities", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/tags/{id}/merge", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups/{id}/members", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups/{id}/merge", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups/{id}/release", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups/{id}/dissolve", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/recording-groups/{id}/keep-sports", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/recording-groups/{id}/primary", userScope(ScopeActivitiesWrite))
	add(http.MethodPatch, "/api/v1/recording-groups/{id}/sport-type", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/fusion-candidates/dismiss", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/fusion-candidates/restore", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/fusion-queue/rescan", userScope(ScopeActivitiesWrite))
	add(http.MethodPost, "/api/v1/analytics/insights/refresh", userScope(ScopeActivitiesWrite))

	// ── health:read ──────────────────────────────────────────────────────────
	for _, path := range []string{
		"/api/v1/health/daily-summary",
		"/api/v1/health/sleep",
		"/api/v1/health/hrv",
		"/api/v1/health/weight",
		"/api/v1/health/readiness",
		"/api/v1/health/training-load",
		"/api/v1/health/stress",
		"/api/v1/health/spo2",
		"/api/v1/health/blood-pressure",
		"/api/v1/health/fitness-age",
		"/api/v1/health/overview",
		"/api/v1/health/monitoring",
		"/api/v1/health/monitoring/daily",
		"/api/v1/activities/{id}/health-context",
		"/api/v1/user/readiness-preferences",
		// Analytics health read endpoints
		"/api/v1/analytics/hrv",
		"/api/v1/analytics/hrv/correlation",
		"/api/v1/analytics/hrv/dfa-alpha1",
		"/api/v1/analytics/hrv/today",
		"/api/v1/analytics/hrv-extended",
		"/api/v1/analytics/sleep",
		"/api/v1/analytics/weight",
		"/api/v1/analytics/health-metrics",
		"/api/v1/analytics/activity-glucose",
		"/api/v1/analytics/readiness",
	} {
		add(http.MethodGet, path, userScope(ScopeHealthRead))
	}

	// ── health:write ─────────────────────────────────────────────────────────
	add(http.MethodPost, "/api/v1/import/health-data", userScope(ScopeHealthWrite))
	add(http.MethodPost, "/api/v1/health/weight", userScope(ScopeHealthWrite))
	add(http.MethodPost, "/api/v1/health/blood-pressure", userScope(ScopeHealthWrite))
	add(http.MethodPost, "/api/v1/health/resting-heart-rate", userScope(ScopeHealthWrite))
	add(http.MethodPut, "/api/v1/user/readiness-preferences", userScope(ScopeHealthWrite))

	// ── gear:read ────────────────────────────────────────────────────────────
	for _, path := range []string{
		"/api/v1/gear/schema",
		"/api/v1/gear/summary",
		"/api/v1/gear",
		"/api/v1/gear/component-presets",
		"/api/v1/gear/maintenance-alerts",
		"/api/v1/gear/pending-review",
		"/api/v1/gear/duplicate-candidates",
		"/api/v1/gear/distinct-pairs",
		"/api/v1/gear/{id}",
		"/api/v1/gear/{id}/costs",
		"/api/v1/gear/{id}/documents",
		"/api/v1/gear/documents/{docId}/download",
		"/api/v1/gear/{id}/setups",
		"/api/v1/gear/{id}/chain-rotation",
		"/api/v1/gear/components/{id}/history",
		"/api/v1/gear/components/{id}/services",
		"/api/v1/gear/components/{id}/service-intervals",
		"/api/v1/gear/components/{id}/documents",
		"/api/v1/hardware",
		"/api/v1/hardware/{id}",
		"/api/v1/hardware/{id}/activities",
		"/api/v1/hardware/{id}/value-rules",
	} {
		add(http.MethodGet, path, userScope(ScopeGearRead))
	}

	// ── gear:write ───────────────────────────────────────────────────────────
	add(http.MethodPost, "/api/v1/gear", userScope(ScopeGearWrite))
	add(http.MethodPatch, "/api/v1/gear/{id}/review", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/components/swap", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/{id}", userScope(ScopeGearWrite))
	add(http.MethodPatch, "/api/v1/gear/{id}/status", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/merge/preview", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/merge", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/{id}/distinct-from/{otherId}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/{id}/distinct-from/{otherId}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/components", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/documents", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/documents/{docId}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/setups", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/chain-rotation", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/{id}/chain-rotation/swap", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/chain-rotation/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/chain-rotation/{id}", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/setups/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/setups/{id}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/setups/{id}/activate", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/components/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/components/{id}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/components/{id}/remove", userScope(ScopeGearWrite))
	add(http.MethodPatch, "/api/v1/gear/components/{id}/status", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/components/{id}/transfer", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/components/{id}/services", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/services/{id}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/components/{id}/service-intervals", userScope(ScopeGearWrite))
	add(http.MethodPut, "/api/v1/gear/service-intervals/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/gear/service-intervals/{id}", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/gear/components/{id}/documents", userScope(ScopeGearWrite))
	add(http.MethodPost, "/api/v1/hardware/merge", userScope(ScopeGearWrite))
	add(http.MethodPatch, "/api/v1/hardware/{id}", userScope(ScopeGearWrite))
	add(http.MethodDelete, "/api/v1/hardware/{id}", userScope(ScopeGearWrite))
	// Device value rules change the effective totals of the device's
	// activities (decisions are activity data), so writing them also
	// needs activities:write.
	deviceValueRuleWrite := ScopeRule{AnyOf: []string{ScopeGearWrite}, AllOf: []string{ScopeActivitiesWrite}}
	add(http.MethodPut, "/api/v1/hardware/{id}/value-rules/{metric}", deviceValueRuleWrite)
	add(http.MethodDelete, "/api/v1/hardware/{id}/value-rules/{metric}", deviceValueRuleWrite)

	// ── routes:read ──────────────────────────────────────────────────────────
	for _, path := range []string{
		"/api/v1/routes",
		"/api/v1/routes/{id}",
		"/api/v1/routes/{id}/gpx",
		"/api/v1/routes/{id}/photos/{photoId}/thumb",
		"/api/v1/routes/{id}/photos/{photoId}/preview",
		"/api/v1/routes/{id}/photos/{photoId}/full",
		"/api/v1/routing/status",
		"/api/v1/routing/profiles",
		"/api/v1/routing/profiles/defaults/{name}",
		"/api/v1/routing/profiles/{id}/export",
		"/api/v1/geo/search",
		"/api/v1/custom-maps",
		"/api/v1/custom-maps/{mapID}/markers",
		"/api/v1/custom-maps/{mapID}/markers/{markerID}/image",
		// Optional-auth read routes (IsAdminKey stays false so only own/public items are visible)
		"/api/v1/route-publications",
		"/api/v1/segments",
		"/api/v1/segments/{id}",
		"/api/v1/segments/{id}/leaderboard",
		"/api/v1/segments/{id}/versions",
		"/api/v1/segments/{id}/export",
		"/api/v1/target-places",
		"/api/v1/target-places/{id}",
		"/api/v1/target-regions",
		"/api/v1/target-regions/{id}",
		"/api/v1/target-collections",
		"/api/v1/target-collections/{id}",
		"/api/v1/target-overlays/summary",
		"/api/v1/target-overlays/observations",
		"/api/v1/target-overlays/reports",
		"/api/v1/target-overlays/reports/{id}",
		"/api/v1/target-overlays/content",
	} {
		add(http.MethodGet, path, userScope(ScopeRoutesRead))
	}
	add(http.MethodPost, "/api/v1/elevation/query", userScope(ScopeRoutesRead))
	add(http.MethodPost, "/api/v1/elevation/profile", userScope(ScopeRoutesRead))
	add(http.MethodPost, "/api/v1/isochrone", userScope(ScopeRoutesRead))
	add(http.MethodGet, "/api/v1/segments/{id}/course-activities", ScopeRule{AnyOf: []string{ScopeRoutesRead}, AllOf: []string{ScopeActivitiesRead}})
	add(http.MethodPost, "/api/v1/segments/export", userScope(ScopeRoutesRead))

	// ── routes:write ─────────────────────────────────────────────────────────
	// Explicitly excludes /routes/from-activity/*, /routes/{id}/publish-course,
	// /routes/{id}/publication-privacy-review, and /route-publications/{id}/relationships.
	add(http.MethodPost, "/api/v1/routes", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/sport-assignments", userScope(ScopeRoutesWrite))
	add(http.MethodPatch, "/api/v1/routes/{id}", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/routes/{id}", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/duplicate", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/snapshots", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/fork", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/relationships", userScope(ScopeRoutesWrite))
	add(http.MethodPut, "/api/v1/routes/{id}/tags", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/tags/{tagId}", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/routes/{id}/tags/{tagId}", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/{id}/photos", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/routes/{id}/photos/{photoId}", userScope(ScopeRoutesWrite))
	add(http.MethodPut, "/api/v1/routes/{id}/photos/reorder", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routing/route", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routes/suggest", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routing/route-internal", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routing/profiles", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/routing/profiles/import", userScope(ScopeRoutesWrite))
	add(http.MethodPut, "/api/v1/routing/profiles/{id}", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/routing/profiles/{id}", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/custom-maps", userScope(ScopeRoutesWrite))
	add(http.MethodPut, "/api/v1/custom-maps/{mapID}", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/custom-maps/{mapID}", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/custom-maps/{mapID}/markers", userScope(ScopeRoutesWrite))
	add(http.MethodPut, "/api/v1/custom-maps/{mapID}/markers/{markerID}", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/custom-maps/{mapID}/markers/{markerID}", userScope(ScopeRoutesWrite))
	add(http.MethodPost, "/api/v1/custom-maps/{mapID}/markers/{markerID}/image", userScope(ScopeRoutesWrite))
	add(http.MethodDelete, "/api/v1/custom-maps/{mapID}/markers/{markerID}/image", userScope(ScopeRoutesWrite))

	// ── profile:read ─────────────────────────────────────────────────────────
	add(http.MethodGet, "/api/v1/me", userScope(ScopeProfileRead))
	add(http.MethodGet, "/api/v1/settings/profile", userScope(ScopeProfileRead))
	add(http.MethodGet, "/api/v1/settings/import", userScope(ScopeProfileRead))

	// ── admin:ops (also satisfied by admin:full) ─────────────────────────────
	add(http.MethodPost, "/api/v1/admin/backfill-heatmap", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-weather", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-enrichment", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-sunrise-sunset", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-timezones", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-activity-enrichments", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-activity-countries", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/phash-backfill", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-developer-apps", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/backfill-developer-field-columns", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/detect-max-hr", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/activities/recompute-all", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/activities/recompute-status", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/recompute-tss", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/best-efforts/recalc-all", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/streams/dedup/dry-run", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/streams/dedup/latest", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/streams/dedup/{jobID}", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/photos/recompute-previews", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/photos/recompute-thumbnails", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/photos/recompute-embeddings", adminScope(ScopeAdminOps))
	// OSM
	add(http.MethodGet, "/api/v1/admin/osm-status", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/osm-regions/status", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/osm-disk-usage", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/osm-import/retry-enrichment", adminScope(ScopeAdminOps))
	// Geodata areas. The list every user sees (GET /api/v1/geodata/areas)
	// and the user's area requests (/api/v1/geodata/requests) are
	// deliberately not registered: session only.
	add(http.MethodGet, "/api/v1/admin/geodata/catalog", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/geodata/areas", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/plan", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/areas", adminScope(ScopeAdminOps))
	add(http.MethodPatch, "/api/v1/admin/geodata/areas/{id}", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/geodata/areas/{id}", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/areas/{id}/{action}", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/areas/{id}/planned-changes", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/geodata/planned-changes/{id}", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/geodata/suggestions", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/geodata/storage", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/offline/update", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/offline/retry", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/cleanup", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/geodata/cleanup", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/cleanup-intermediate", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/geodata/cleanup-intermediate", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/geodata/defaults", adminScope(ScopeAdminOps))
	add(http.MethodPut, "/api/v1/admin/geodata/defaults", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/geodata/requests", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/requests/{id}/approve", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/geodata/requests/{id}/decline", adminScope(ScopeAdminOps))
	// DEM
	add(http.MethodGet, "/api/v1/admin/dem-status", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/dem/status", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/dem/import", adminScope(ScopeAdminOps))
	// Background jobs
	add(http.MethodGet, "/api/v1/admin/tasks", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/task-schedules", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/task-schedules", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/task-schedules/preview", adminScope(ScopeAdminOps))
	add(http.MethodPatch, "/api/v1/admin/task-schedules/{id}", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/task-schedules/{id}", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/task-schedules/{id}/run-now", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/task-runs", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/task-runs/{id}/cancel", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/task-workers", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/task-settings", adminScope(ScopeAdminOps))
	add(http.MethodPut, "/api/v1/admin/task-settings", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/task-db-jobs", adminScope(ScopeAdminOps))
	// Routing infrastructure
	add(http.MethodGet, "/api/v1/admin/routing/vf-encoding-coverage", adminScope(ScopeAdminOps))
	add(http.MethodPut, "/api/v1/admin/routing/cache-budget", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/routing/brouter-profiles", adminScope(ScopeAdminOps))
	add(http.MethodDelete, "/api/v1/admin/routing/brouter-profiles/{name}", adminScope(ScopeAdminOps))
	// System diagnostics & Storage
	add(http.MethodGet, "/api/v1/admin/system-status", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/system-status/export", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/speech", adminScope(ScopeAdminOps))
	add(http.MethodGet, "/api/v1/admin/storage", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/storage/reconcile", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/storage/backfill-thumbnails", adminScope(ScopeAdminOps))
	add(http.MethodPost, "/api/v1/admin/storage/backfill-meta", adminScope(ScopeAdminOps))

	// ── admin:full ───────────────────────────────────────────────────────────
	// Destructive stream deduplication
	add(http.MethodPost, "/api/v1/admin/streams/dedup/apply", adminScope(ScopeAdminFull))
	// LLM config
	add(http.MethodGet, "/api/v1/admin/llm-config", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/llm-config/{role}", adminScope(ScopeAdminFull))
	add(http.MethodPatch, "/api/v1/admin/llm-config/{role}/eval-waiver", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/llm-config/{role}/eval", adminScope(ScopeAdminFull))
	add(http.MethodDelete, "/api/v1/admin/llm-config/{role}/model-evals", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/llm-config/models", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/llm-config/max-auto-confirm-level", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/llm-config/max-auto-confirm-level", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/llm-config/models", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/llm-config/test", adminScope(ScopeAdminFull))
	// User management & audit log
	add(http.MethodGet, "/api/v1/admin/users", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/activate", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/deactivate", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/reset-password", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/users/{id}/sessions", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/revoke-sessions", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/users/{id}/api-keys", adminScope(ScopeAdminFull))
	add(http.MethodDelete, "/api/v1/admin/users/{id}/api-keys/{keyId}", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/revoke-api-keys", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/hotfolder", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/set-admin", adminScope(ScopeAdminFull))
	add(http.MethodDelete, "/api/v1/admin/users/{id}", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/audit-log", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/restore", adminScope(ScopeAdminFull))
	// Server settings & email templates
	add(http.MethodGet, "/api/v1/admin/encryption", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/settings", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/settings", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/settings/reload", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/settings/test-email", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/email/templates", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/email/templates/{key}", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/email/templates/{key}", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/email/templates/{key}/preview", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/email/templates/{key}/test", adminScope(ScopeAdminFull))
	add(http.MethodDelete, "/api/v1/admin/email/templates/{key}", adminScope(ScopeAdminFull))
	// Library admin settings & user rename
	add(http.MethodGet, "/api/v1/admin/library-settings", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/library-settings", adminScope(ScopeAdminFull))
	add(http.MethodGet, "/api/v1/admin/users/{id}/library-dir", adminScope(ScopeAdminFull))
	add(http.MethodPut, "/api/v1/admin/users/{id}/library-dir", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/users/{id}/files/{type}/rename-execute", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/rename-execute-bulk", adminScope(ScopeAdminFull))
	// Map layers & system layer visibility
	add(http.MethodGet, "/api/v1/admin/map-layers", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/map-layers", adminScope(ScopeAdminFull))
	add(http.MethodPatch, "/api/v1/admin/map-layers/{id}", adminScope(ScopeAdminFull))
	add(http.MethodDelete, "/api/v1/admin/map-layers/{id}", adminScope(ScopeAdminFull))
	add(http.MethodPost, "/api/v1/admin/map-layers/sort", adminScope(ScopeAdminFull))
	add(http.MethodPatch, "/api/v1/admin/weather-sources/{key}", adminScope(ScopeAdminFull))
	add(http.MethodPatch, "/api/v1/admin/system-layer-visibility/{key}", adminScope(ScopeAdminFull))

	// ── agent:access ─────────────────────────────────────────────────────────
	// The one route for the key of an external access. Such a key has no other
	// scope, and no other key can have this one.
	add(http.MethodPost, "/api/v1/mcp", userScope(database.AgentAccessKeyScope))

	return p
}

// CollectValidChiRoutes walks a chi router and returns all concrete
// (Method, NormalizeChiPattern(route)) pairs, excluding mSTUB mount placeholders.
func CollectValidChiRoutes(root chi.Routes) map[RouteKey]struct{} {
	valid := make(map[RouteKey]struct{})
	_ = chi.Walk(root, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		valid[RouteKey{Method: method, Pattern: NormalizeChiPattern(route)}] = struct{}{}
		return nil
	})
	return valid
}

// APIScopeEnforcer enforces the default-deny route-to-scope allowlist for
// API-key authenticated requests while passing JWT requests through untouched.
type APIScopeEnforcer struct {
	rootRouter  chi.Routes
	policy      map[RouteKey]ScopeRule
	validOnce   sync.Once
	validRoutes map[RouteKey]struct{}
}

// NewAPIScopeEnforcer creates an enforcer bound to rootRouter and policy.
// Call Freeze() after all routes are mounted on rootRouter (or let the first
// API-key request initialize the valid-route index lazily via sync.Once).
func NewAPIScopeEnforcer(rootRouter chi.Routes, policy map[RouteKey]ScopeRule) *APIScopeEnforcer {
	return &APIScopeEnforcer{
		rootRouter: rootRouter,
		policy:     policy,
	}
}

// Freeze snapshots all registered routes from rootRouter so request-time
// mSTUB filtering performs O(1) map lookups with zero synchronization overhead.
func (e *APIScopeEnforcer) Freeze() {
	e.validOnce.Do(func() {
		e.validRoutes = CollectValidChiRoutes(e.rootRouter)
	})
}

func (e *APIScopeEnforcer) isValidRoute(method, pattern string) bool {
	e.Freeze()
	_, ok := e.validRoutes[RouteKey{Method: method, Pattern: pattern}]
	return ok
}

// Middleware enforces scope rules on API-key requests and promotes IsAdminKey
// exclusively when an authorized /api/v1/admin/* route is matched.
func (e *APIScopeEnforcer) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsAPIKeyAuth(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}

		// Compute routePath identically to chi's mux.routeHTTP.
		routePath := r.URL.RawPath
		if routePath == "" {
			routePath = r.URL.Path
		}
		if routePath == "" {
			routePath = "/"
		}

		rctx := chi.NewRouteContext()
		if !e.rootRouter.Match(rctx, r.Method, routePath) {
			// Unknown path or unsupported method — let chi return 404/405.
			next.ServeHTTP(w, r)
			return
		}

		pattern := NormalizeChiPattern(rctx.RoutePattern())
		if !e.isValidRoute(r.Method, pattern) {
			// Matched an mSTUB mounted sub-router root that does not register
			// r.Method — let chi return its standard 404/405.
			next.ServeHTTP(w, r)
			return
		}

		rule, ok := e.policy[RouteKey{Method: r.Method, Pattern: pattern}]
		if !ok {
			writeJSONError(w, http.StatusForbidden, "scope_not_allowed")
			return
		}

		if rule.IsAdminRoute && !GetUserIsAdmin(r.Context()) {
			writeJSONError(w, http.StatusForbidden, "admin required")
			return
		}

		if !rule.SatisfiedBy(GetAPIKeyScopes(r.Context())) {
			body := map[string]any{
				"error":           "insufficient_scope",
				"required_scopes": rule.AnyOf,
			}
			if len(rule.AllOf) > 0 {
				body["required_all_scopes"] = rule.AllOf
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(body)
			return
		}

		if rule.IsAdminRoute {
			ctx := context.WithValue(r.Context(), IsAdminKey, true)
			r = r.WithContext(ctx)
		}

		next.ServeHTTP(w, r)
	})
}
