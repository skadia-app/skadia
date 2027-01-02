package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// savePlannedRouteArgs names the preview and what the user decides about the
// route. Everything else comes from the preview.
type savePlannedRouteArgs struct {
	PreviewToken string `json:"preview_token"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	SportType    string `json:"sport_type"`
	SubType      string `json:"sub_type,omitempty"`
	IsElectric   *bool  `json:"is_electric,omitempty"`
	IsIndoor     *bool  `json:"is_indoor,omitempty"`
	IsVirtual    *bool  `json:"is_virtual,omitempty"`
	IsCommute    *bool  `json:"is_commute,omitempty"`
}

func SavePlannedRouteTool() *Tool {
	return &Tool{
		Name:  "save_planned_route",
		Group: GroupRouting,
		// Every area a place of the preview can come from (placeAreas) belongs here.
		Rights:               rightsIn(agent.ScopeRoutes, agent.ScopePlanning),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Input:                explained,
		Description:          "Save the calculated route of a route_preview_token after user confirmation. Pass the full token of the route the user means, never its route_label or a guess. If it is unclear which route is meant, ask by length and route_label; if its token is missing or gone, plan it again.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["preview_token","name","sport_type"],"properties":{"preview_token":{"type":"string","format":"uuid"},"name":{"type":"string","minLength":1},"description":{"type":"string"},"sport_type":{"type":"string","minLength":1},"sub_type":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Unavailable: "requires a short-lived chat reference"},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeSavePlannedRoute,
		SummaryParams:        []string{"route"},
		PrepareWrite:         prepareSavePlannedRoute,
		ExecuteWrite:         executeSavePlannedRoute,
		Bound:                &BoundWrite{Request: savePlannedRouteRequest, Take: takeRoutePreview},
	}
}

func summarizeSavePlannedRoute(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var args savePlannedRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return WriteSummary{}, err
	}
	return savePlannedRouteSummary(args.Name), nil
}

func savePlannedRouteSummary(name string) WriteSummary {
	name = strings.TrimSpace(name)
	return WriteSummary{
		Text:   fmt.Sprintf("Save route '%s'", name),
		Params: map[string]any{"route": name},
	}
}

func savePlannedRouteRequest(raw json.RawMessage) (json.RawMessage, error) {
	args, _, err := decodeSavePlannedRoute(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(args)
}

// decodeSavePlannedRoute returns the arguments in one spelling and the route
// with only what they decide.
func decodeSavePlannedRoute(raw json.RawMessage) (savePlannedRouteArgs, *model.PlannedRoute, error) {
	var args savePlannedRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, nil, agent.ToolInputError("save_planned_route has arguments of a wrong type")
	}
	for _, text := range []*string{&args.PreviewToken, &args.Name, &args.Description, &args.SportType, &args.SubType} {
		*text = strings.TrimSpace(*text)
	}
	args.Name = singleLineName(args.Name)
	if args.PreviewToken == "" || args.Name == "" || args.SportType == "" {
		return args, nil, agent.ToolInputError("preview_token, name and sport_type must not be empty")
	}
	route := &model.PlannedRoute{Name: args.Name, SportType: args.SportType}
	if args.Description != "" {
		route.Description = &args.Description
	}
	if args.SubType != "" {
		route.SubType = &args.SubType
	}
	if err := database.NormalizeNewRouteSport(route); err != nil {
		return args, nil, agent.ToolInputError("sport_type and sub_type are no sport a route can have")
	}
	for _, modifier := range []struct {
		name  string
		asked **bool
		value *bool
	}{
		{"is_electric", &args.IsElectric, &route.IsElectric},
		{"is_indoor", &args.IsIndoor, &route.IsIndoor},
		{"is_virtual", &args.IsVirtual, &route.IsVirtual},
		{"is_commute", &args.IsCommute, &route.IsCommute},
	} {
		if asked := *modifier.asked; asked != nil && !*asked && *modifier.value {
			return args, nil, agent.ToolInputError(modifier.name + " contradicts the sport; ask the user which one is right")
		} else if asked != nil && *asked {
			*modifier.value = true
		}
		*modifier.asked = modifier.value
	}
	args.SportType, args.SubType = route.SportType, ""
	if route.SubType != nil {
		args.SubType = *route.SubType
	}
	return args, route, nil
}

func prepareSavePlannedRoute(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (*PreparedWrite, error) {
	args, route, err := decodeSavePlannedRoute(raw)
	if err != nil {
		return nil, err
	}
	preview, ref, err := loadRoutePreview(deps, agent.AccessRightsFrom(ctx), args.PreviewToken)
	if err != nil {
		return nil, err
	}
	prepared, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	summary := savePlannedRouteSummary(args.Name)
	return &PreparedWrite{
		Summary: summary.Text, SummaryParams: summary.Params, Args: prepared,
		Preview: plannedRoutePreview{
			Kind: "planned_route", Name: route.Name, Description: route.Description, SportType: route.SportType, SubType: route.SubType,
			IsElectric: route.IsElectric, IsIndoor: route.IsIndoor, IsVirtual: route.IsVirtual, IsCommute: route.IsCommute,
			RouteLabel: ref.Label, Profile: preview.ProfileLabel, Points: preview.shownPoints(),
			TotalDistanceM: *preview.Route.TotalDistanceM, PreviewExpiresAt: ref.ExpiresAt.UTC().Format(time.RFC3339),
		},
	}, nil
}

// plannedRoutePreview is what the user confirms.
type plannedRoutePreview struct {
	Kind             string       `json:"kind"`
	Name             string       `json:"name"`
	Description      *string      `json:"description,omitempty"`
	SportType        string       `json:"sport_type"`
	SubType          *string      `json:"sub_type,omitempty"`
	IsElectric       bool         `json:"is_electric"`
	IsIndoor         bool         `json:"is_indoor"`
	IsVirtual        bool         `json:"is_virtual"`
	IsCommute        bool         `json:"is_commute"`
	RouteLabel       string       `json:"route_label"`
	Profile          string       `json:"profile"`
	Points           []shownPoint `json:"points"`
	TotalDistanceM   float64      `json:"total_distance_m"`
	PreviewExpiresAt string       `json:"preview_expires_at"`
}

type shownPoint struct {
	Name string  `json:"name,omitempty"`
	Lat  float64 `json:"lat"`
	Lng  float64 `json:"lng"`
}

func (p routePreview) shownPoints() []shownPoint {
	out := make([]shownPoint, len(p.Points))
	for i, point := range p.Points {
		position := p.Route.Waypoints[i].LatLng
		out[i] = shownPoint{Name: singleLineName(point.Name), Lat: position[0], Lng: position[1]}
	}
	return out
}

// takeRoutePreview uses up the preview in the transaction that saves the route.
func takeRoutePreview(ctx context.Context, db *database.DB, tx pgx.Tx, userID string, raw json.RawMessage) ([]byte, error) {
	args, _, err := decodeSavePlannedRoute(raw)
	if err != nil {
		return nil, err
	}
	if !model.IsCanonicalUUID(args.PreviewToken) {
		return nil, agent.ErrRoutePreviewGone
	}
	payload, err := db.TakeRouteReferenceTx(ctx, tx, userID, database.RouteReferencePreview, previewReferenceVersion, args.PreviewToken)
	if errors.Is(err, errNoReference) {
		return nil, agent.ErrRoutePreviewGone
	}
	return payload, err
}

func executeSavePlannedRoute(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	_, decided, err := decodeSavePlannedRoute(raw)
	if err != nil {
		return nil, err
	}
	var preview routePreview
	if json.Unmarshal(deps.Taken, &preview) != nil || !preview.complete() {
		return nil, agent.ErrRoutePreviewGone
	}
	route := preview.Route
	route.UserID, route.Name, route.Description = userID, decided.Name, decided.Description
	route.SportType, route.SubType = decided.SportType, decided.SubType
	route.IsElectric, route.IsIndoor, route.IsVirtual, route.IsCommute = decided.IsElectric, decided.IsIndoor, decided.IsVirtual, decided.IsCommute
	routeID, err := deps.DB.CreateRouteTx(ctx, deps.Tx, &route)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "route_id": routeID}, nil
}
