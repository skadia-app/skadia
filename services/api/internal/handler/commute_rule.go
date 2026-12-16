package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// Phase 4b.A.2.1b — invariant gate against the commute_auto system_type.
// If a future refactor accidentally removes "commute_auto" from
// automation.OnDemandSystemTypes, the gate must abort BEFORE any INSERT
// is attempted. Otherwise we'd produce a row with system_type='commute_auto'
// that no sweep manages and no validation accepts.
//
// commuteSystemTypeValidator is a package variable so tests can swap it.
var commuteSystemTypeValidator = automation.IsValidSystemType

var errCommuteAutoNotInWhitelist = errors.New("commute_auto missing from automation.SystemRules / OnDemandSystemTypes — invariant breach")

func validateCommuteAutoSystemType() error {
	if !commuteSystemTypeValidator(commuteAutoSystemType) {
		return errCommuteAutoNotInWhitelist
	}
	return nil
}

const (
	commuteAutoSystemType = "commute_auto"
	commuteTagSystemCode  = "is_commute"
	commuteRadiusM        = 200.0
)

type commuteRuleRequest struct {
	ActivityID  string `json:"activity_id"`
	StartZoneID string `json:"start_zone_id"`
	EndZoneID   string `json:"end_zone_id"`
	// For roundtrip: user specifies the intermediate destination
	DestLat    *float64 `json:"dest_lat,omitempty"`
	DestLon    *float64 `json:"dest_lon,omitempty"`
	DestZoneID string   `json:"dest_zone_id"`
}

type commuteRuleResponse struct {
	RuleID  string `json:"rule_id"`
	Created bool   `json:"created"`
	Saved   bool   `json:"saved"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message"`
}

func (h *Handler) CreateOrExtendCommuteRule(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	var req commuteRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid request body", r.URL.Path)
		return
	}

	if (req.DestLat == nil) != (req.DestLon == nil) ||
		(req.DestLat != nil && (req.DestZoneID != "" || !validLatLng(*req.DestLat, *req.DestLon))) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "provide a valid dest_lat/dest_lon pair or dest_zone_id", r.URL.Path)
		return
	}
	if req.ActivityID != "" && (req.StartZoneID != "" || req.EndZoneID != "") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id and zone endpoints are mutually exclusive", r.URL.Path)
		return
	}

	var startLat, startLon, endLat, endLon float64
	if req.ActivityID != "" {
		coords, err := h.DB.GetActivityStartEnd(ctx, req.ActivityID, userID)
		if err != nil {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found or has no GPS", r.URL.Path)
			return
		}
		startLat, startLon, endLat, endLon = coords[0], coords[1], coords[2], coords[3]
	} else if req.StartZoneID != "" && req.EndZoneID != "" {
		centers, err := h.DB.GetPrivacyZoneCenters(ctx, []string{req.StartZoneID, req.EndZoneID}, userID)
		start, hasStart := centers[req.StartZoneID]
		end, hasEnd := centers[req.EndZoneID]
		if err != nil || len(centers) != 2 || !hasStart || !hasEnd {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "zones not found", r.URL.Path)
			return
		}
		startLat, startLon = start[0], start[1]
		endLat, endLon = end[0], end[1]
	} else {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_id or start_zone_id+end_zone_id required", r.URL.Path)
		return
	}

	if !validLatLng(startLat, startLon) || !validLatLng(endLat, endLon) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid commute endpoints", r.URL.Path)
		return
	}

	makeBranches := makeCommuteBranches
	createdMessage, extendedMessage := "Commute rule created", "Route added to existing commute rule"
	if geo.DistanceHaversine(startLat, startLon, endLat, endLon) <= commuteRadiusM {
		// On round trips the intermediate destination identifies the route.
		switch {
		case req.DestZoneID != "":
			centers, err := h.DB.GetPrivacyZoneCenters(ctx, []string{req.DestZoneID}, userID)
			coords, ok := centers[req.DestZoneID]
			if err != nil || !ok {
				httputil.WriteError(w, http.StatusNotFound, "Not Found", "destination zone not found", r.URL.Path)
				return
			}
			endLat, endLon = coords[0], coords[1]
			if !validLatLng(endLat, endLon) {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid destination zone coordinates", r.URL.Path)
				return
			}
		case req.DestLat != nil:
			endLat, endLon = *req.DestLat, *req.DestLon
		default:
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Round Trip",
				"round-trip activity requires dest_lat/dest_lon or dest_zone_id", r.URL.Path)
			return
		}
		makeBranches = makeCommuteRoundtripBranches
		createdMessage, extendedMessage = "Roundtrip commute rule created", "Roundtrip route added to existing commute rule"
	} else if req.DestLat != nil || req.DestZoneID != "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "intermediate destination requires a round trip", r.URL.Path)
		return
	}

	// Advisory lock per user — session-level with pinned connection.
	lockKey := dbutil.AdvisoryLockKey(userID + "_commute_rule")

	conn, err := h.DB.Pool.Acquire(ctx)
	if err != nil {
		slog.Error("commute rule: pool acquire failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "pool acquire failed", r.URL.Path)
		return
	}
	discard := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Conn().Close(closeCtx)
		conn.Release()
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		discard()
		slog.Error("commute rule: advisory lock failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock failed", r.URL.Path)
		return
	}
	unlock := sync.OnceValue(func() bool {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var released bool
		err := conn.QueryRow(unlockCtx, "SELECT pg_advisory_unlock($1)", lockKey).Scan(&released)
		if err != nil || !released {
			slog.Warn("commute rule: release session lock failed", "error", err)
			discard()
			return false
		}
		conn.Release()
		return true
	})
	defer unlock()

	tagID, err := h.DB.GetSystemTagIDByCode(ctx, userID, commuteTagSystemCode)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "Pendeln tag not found — check enrichment settings", r.URL.Path)
		return
	}

	existingRule, err := h.DB.GetRuleBySystemType(ctx, userID, commuteAutoSystemType)
	if err != nil {
		slog.Error("commute rule: GetRuleBySystemType failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load rule", r.URL.Path)
		return
	}

	status, message := http.StatusCreated, createdMessage
	var saved *model.AutomationRule
	if existingRule != nil {
		branches := makeBranches("else_if", startLat, startLon, endLat, endLon, commuteRadiusM, tagID)
		saved, err = extendCommuteRuleRaw(ctx, h.DB, existingRule, branches)
		switch {
		case errors.Is(err, errCommuteDuplicate):
			httputil.WriteJSON(w, http.StatusConflict, commuteRuleResponse{RuleID: existingRule.ID, Message: "Route already exists in commute rule"})
			return
		case errors.Is(err, errCommuteLimit):
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Limit Reached", "max 20 commute routes — delete old routes in /workshop/rules", r.URL.Path)
			return
		case err != nil:
			slog.Error("commute rule: extend failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to extend rule", r.URL.Path)
			return
		}
		status, message = http.StatusOK, extendedMessage
	} else {
		branches := makeBranches("if", startLat, startLon, endLat, endLon, commuteRadiusM, tagID)
		saved, err = createCommuteRuleRaw(ctx, h.DB, userID, branches)
		if err != nil {
			slog.Error("commute rule: create failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create rule", r.URL.Path)
			return
		}
	}

	resp := commuteRuleResponse{RuleID: saved.ID, Created: existingRule == nil, Saved: true, Message: message}
	// Release the session and its pinned connection before waiting for an
	// activity lock. Only evaluate the revision returned by the save.
	released := unlock()
	switch {
	case req.ActivityID == "":
		resp.Reason = "no_activity"
	case !released:
		resp.Reason = "apply_failed"
	case !saved.IsActive:
		resp.Reason = "rule_inactive"
	default:
		release, err := h.DB.AcquireActivityPostProcessLock(ctx, req.ActivityID)
		if err == nil {
			defer release()
			resp.Applied, err = h.applyRulesAndReconcile(ctx, req.ActivityID, userID, []model.AutomationRule{*saved},
				automation.Manual, automation.ApplyOptions{}, activitysync.ReconcileOptions{})
		}
		if err != nil {
			slog.Warn("commute rule: apply failed", "rule_id", saved.ID, "error", err)
			resp.Reason = "apply_failed"
		} else if !resp.Applied {
			resp.Reason = "unchanged"
		}
	}
	httputil.WriteJSON(w, status, resp)
}

type commuteRoute struct {
	startLat, startLon, destLat, destLon float64
	roundTrip                            bool
}

// commuteRoutes never combines geofences from different condition groups.
func commuteRoutes(raw json.RawMessage) []commuteRoute {
	type condition struct {
		Field string          `json:"field"`
		Value json.RawMessage `json:"value"`
	}
	type group struct {
		Conditions []condition `json:"conditions"`
	}
	var branches []struct {
		Groups []group `json:"condition_groups"`
	}
	if json.Unmarshal(raw, &branches) != nil {
		return nil
	}

	type geofence struct {
		Check string   `json:"check"`
		Lat   *float64 `json:"lat"`
		Lon   *float64 `json:"lon"`
	}
	var routes []commuteRoute
	for _, b := range branches {
		for _, g := range b.Groups {
			var start, end, dwell *geofence
			for _, c := range g.Conditions {
				if c.Field != "geofence" {
					continue
				}
				var fence geofence
				if json.Unmarshal(c.Value, &fence) != nil || fence.Lat == nil || fence.Lon == nil ||
					!validLatLng(*fence.Lat, *fence.Lon) {
					continue
				}
				switch fence.Check {
				case "start":
					start = &fence
				case "end":
					end = &fence
				case "dwell":
					dwell = &fence
				}
			}
			if start == nil || end == nil {
				continue
			}
			if dwell != nil {
				end = dwell
			}
			routes = append(routes, commuteRoute{
				startLat: *start.Lat, startLon: *start.Lon, destLat: *end.Lat, destLon: *end.Lon, roundTrip: dwell != nil,
			})
		}
	}
	return routes
}

func commuteRouteExists(routes []commuteRoute, candidate commuteRoute) bool {
	return slices.ContainsFunc(routes, func(route commuteRoute) bool {
		return route.roundTrip == candidate.roundTrip &&
			geo.DistanceHaversine(candidate.startLat, candidate.startLon, route.startLat, route.startLon) <= commuteRadiusM &&
			geo.DistanceHaversine(candidate.destLat, candidate.destLon, route.destLat, route.destLon) <= commuteRadiusM
	})
}

// makeCommuteBranches builds a pair of branches (branchType + "else_if") for A→B and B→A.
func makeCommuteBranches(branchType string, startLat, startLon, endLat, endLon, radiusM float64, tagID string) json.RawMessage {
	makeBranch := func(t string, sLat, sLon, eLat, eLon float64) map[string]any {
		return map[string]any{
			"type": t,
			"condition_groups": []map[string]any{{
				"logic": "and",
				"conditions": []map[string]any{
					{
						"field": "geofence",
						"op":    "eq",
						"value": map[string]any{
							"check": "start", "mode": "inside", "shape": "circle",
							"lat": sLat, "lon": sLon, "radius_m": radiusM,
						},
					},
					{
						"field": "geofence",
						"op":    "eq",
						"value": map[string]any{
							"check": "end", "mode": "inside", "shape": "circle",
							"lat": eLat, "lon": eLon, "radius_m": radiusM,
						},
					},
				},
			}},
			"actions": []map[string]any{{
				"action": "add_tag",
				"params": map[string]any{"tag_id": tagID},
			}},
		}
	}
	branches := []map[string]any{
		makeBranch(branchType, startLat, startLon, endLat, endLon),
		makeBranch("else_if", endLat, endLon, startLat, startLon),
	}
	data, _ := json.Marshal(branches)
	return data
}

// createCommuteRule inserts a new commute_auto system rule and returns its ID.
func createCommuteRule(ctx context.Context, db *database.DB, userID string, startLat, startLon, endLat, endLon, radiusM float64, tagID string) (string, error) {
	saved, err := createCommuteRuleRaw(ctx, db, userID, makeCommuteBranches("if", startLat, startLon, endLat, endLon, radiusM, tagID))
	if err != nil {
		return "", err
	}
	return saved.ID, nil
}

var (
	errCommuteDuplicate = errors.New("commute route already exists")
	errCommuteLimit     = errors.New("max 20 commute routes reached")
)

// Only use the initial lookup for identity. An editor may have changed the
// branches before the lifecycle lock was acquired.
func extendCommuteRuleRaw(ctx context.Context, db *database.DB, rule *model.AutomationRule, newBranches json.RawMessage) (*model.AutomationRule, error) {
	var saved *model.AutomationRule
	err := db.WithUserTx(ctx, rule.UserID, func(tx pgx.Tx) error {
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, rule.UserID); err != nil {
			return err
		}
		var current model.AutomationRule
		if err := tx.QueryRow(ctx, `
			SELECT branches FROM automation_rules
			WHERE id = $1 AND user_id = $2 AND is_system AND system_type = 'commute_auto'
			  AND trigger_event = 'on_enrichment_complete'
			FOR UPDATE`, rule.ID, rule.UserID).Scan(&current.Branches); err != nil {
			return err
		}

		allJSON, err := insertCommuteBranches(current.Branches, newBranches)
		if err != nil {
			return err
		}
		result, err := tx.Exec(ctx, `
			UPDATE automation_rules SET branches = $1::jsonb, version = version + 1, updated_at = NOW()
			WHERE id = $2 AND user_id = $3`, allJSON, rule.ID, rule.UserID)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return fmt.Errorf("commute rule changed during extension")
		}
		if err := database.RefreshTagAutomationTx(ctx, tx, rule.UserID); err != nil {
			return err
		}
		saved, err = db.GetRuleTx(ctx, tx, rule.ID, rule.UserID)
		return err
	})
	return saved, err
}

func insertCommuteBranches(branches, newBranches json.RawMessage) (json.RawMessage, error) {
	var existing, newParsed []json.RawMessage
	if err := json.Unmarshal(branches, &existing); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(newBranches, &newParsed); err != nil {
		return nil, err
	}
	// The builders emit one directed route per branch. A return trip with
	// a stop remains distinct from both of the direct legs.
	routes, requested := commuteRoutes(branches), commuteRoutes(newBranches)
	if len(requested) != len(newParsed) {
		return nil, errors.New("invalid commute route branches")
	}
	missing := newParsed[:0]
	for i, route := range requested {
		if !commuteRouteExists(routes, route) {
			missing = append(missing, newParsed[i])
		}
	}
	if len(missing) == 0 {
		return nil, errCommuteDuplicate
	}
	if len(existing)+len(missing) > 40 {
		return nil, errCommuteLimit
	}
	at := len(existing)
	if at > 0 {
		var last struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(existing[at-1], &last); err != nil {
			return nil, err
		}
		if last.Type == "else" {
			at--
		}
	}
	all, err := json.Marshal(slices.Insert(existing, at, missing...))
	if err != nil {
		return nil, err
	}
	return all, validateCommuteRuleBranches(all)
}

// createCommuteRuleRaw inserts a new commute_auto system rule with pre-built branches JSON.
func createCommuteRuleRaw(ctx context.Context, db *database.DB, userID string, branches json.RawMessage) (*model.AutomationRule, error) {
	if err := validateCommuteAutoSystemType(); err != nil {
		return nil, err
	}
	if err := validateCommuteRuleBranches(branches); err != nil {
		return nil, err
	}
	var saved *model.AutomationRule
	var ruleID string
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO automation_rules
				(user_id, name, is_system, system_type, is_active, priority,
				 trigger_event, conditions, conditions_logic, actions, branches, condition_groups)
			VALUES ($1, 'Pendeln', true, 'commute_auto', true, 0,
				'on_enrichment_complete', '[]'::jsonb, 'and', '[]'::jsonb, $2::jsonb, '[]'::jsonb)
			RETURNING id`,
			userID, branches,
		).Scan(&ruleID); err != nil {
			return err
		}
		if err := database.RefreshTagAutomationTx(ctx, tx, userID); err != nil {
			return err
		}
		var err error
		saved, err = db.GetRuleTx(ctx, tx, ruleID, userID)
		return err
	})
	return saved, err
}

func validateCommuteRuleBranches(branches json.RawMessage) error {
	if err := rules.ValidateSportTaxonomyRuleJSON(rules.SportTaxonomyRuleJSON{
		Conditions:      json.RawMessage(`[]`),
		ConditionGroups: json.RawMessage(`[]`),
		Actions:         json.RawMessage(`[]`),
		Branches:        branches,
	}); err != nil {
		return fmt.Errorf("validate commute automation rule: %w", err)
	}
	if err := rules.ValidateRule(model.AutomationRule{TriggerEvent: "on_enrichment_complete", Branches: branches, IsSystem: true, SystemType: new("commute_auto")}); err != nil {
		return err
	}
	return nil
}

// makeCommuteRoundtripBranches builds 3 branches for a roundtrip commute:
// home→work, work→home, and home→(dwell at work)→home.
func makeCommuteRoundtripBranches(branchType string, homeLat, homeLon, workLat, workLon, radiusM float64, tagID string) json.RawMessage {
	makeBranch := func(t string, conditions []map[string]any) map[string]any {
		return map[string]any{
			"type": t,
			"condition_groups": []map[string]any{{
				"logic":      "and",
				"conditions": conditions,
			}},
			"actions": []map[string]any{{
				"action": "add_tag",
				"params": map[string]any{"tag_id": tagID},
			}},
		}
	}

	gf := func(check string, lat, lon, r float64) map[string]any {
		return map[string]any{
			"field": "geofence",
			"op":    "eq",
			"value": map[string]any{
				"check": check, "mode": "inside", "shape": "circle",
				"lat": lat, "lon": lon, "radius_m": r,
			},
		}
	}

	dwellCond := map[string]any{
		"field": "geofence",
		"op":    "eq",
		"value": map[string]any{
			"check": "dwell", "mode": "inside", "shape": "circle",
			"lat": workLat, "lon": workLon, "radius_m": radiusM,
			"min_dwell_s": 1800, // 30 minutes
		},
	}

	branches := []map[string]any{
		makeBranch(branchType, []map[string]any{
			gf("start", homeLat, homeLon, radiusM),
			gf("end", workLat, workLon, radiusM),
		}),
		makeBranch("else_if", []map[string]any{
			gf("start", workLat, workLon, radiusM),
			gf("end", homeLat, homeLon, radiusM),
		}),
		makeBranch("else_if", []map[string]any{
			gf("start", homeLat, homeLon, radiusM),
			gf("end", homeLat, homeLon, radiusM),
			dwellCond,
		}),
	}
	data, _ := json.Marshal(branches)
	return data
}
