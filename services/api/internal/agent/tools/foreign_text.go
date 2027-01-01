package tools

import "encoding/json"

// ForeignText says whether a tool result can carry text that third parties
// wrote and the user has not reviewed. Once such a result reaches the model,
// automatic write confirmation stops for the rest of the session.
type ForeignText string

const (
	// ForeignTextNone is the user's own data: names and texts entered in
	// Skadia, titles and descriptions from the user's own connected accounts
	// and imported files, instance configuration, and computed values.
	//
	// Place names on the user's own activities (placeNameColumns) also count
	// as "none", although they come from boundary data or an optional
	// reverse geocoder. This is a deliberate exception to the map-data rule
	// below: marking every activity read as external would turn automatic
	// confirmation off for almost every session. The residual risk is
	// accepted. Automatic activity titles, including matching alternatives,
	// contain the same map names. They share the single-line and length
	// bounds. Entered titles stay complete for subsequent edits.
	//
	// Write tools return the records they wrote from the model's arguments
	// and the user's own data, so they are all "none".
	ForeignTextNone ForeignText = "none"
	// ForeignTextExternal is text written by third parties: document and
	// photo content, results of external services (geocoding, weather), names
	// from map data, and objects shared by other users.
	ForeignTextExternal ForeignText = "external"
)

// Valid reports whether f is an explicit classification.
func (f ForeignText) Valid() bool {
	return f == ForeignTextNone || f == ForeignTextExternal
}

// ResultForeignText returns the classification of one call's result. It fails
// closed: an undeclared or unknown value counts as external.
func (t *Tool) ResultForeignText(args json.RawMessage) ForeignText {
	if t == nil {
		return ForeignTextExternal
	}
	if t.ForeignTextFor != nil {
		if v := t.ForeignTextFor(args); v.Valid() {
			return v
		}
		return ForeignTextExternal
	}
	if t.ForeignText == ForeignTextNone {
		return ForeignTextNone
	}
	return ForeignTextExternal
}

// resolveEntityForeignText: activities, gear, tags and planned routes are
// owned by the user; segment matches include public segments of others.
func resolveEntityForeignText(args json.RawMessage) ForeignText {
	var in struct {
		EntityType string `json:"entity_type"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return ForeignTextExternal
	}
	switch in.EntityType {
	case "activity", "gear", "tag", "route":
		return ForeignTextNone
	default:
		return ForeignTextExternal
	}
}

// agentServiceStatusForeignText: the resolver refs of the coverage part can
// come from map data or external geocoding. Calls that check no coverage or pass no refs carry only status
// values and admin/system-authored region labels.
func agentServiceStatusForeignText(args json.RawMessage) ForeignText {
	var in getAgentServiceStatusArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return ForeignTextExternal
	}
	if !selectedStatusServices(in.Services)["coverage"] {
		return ForeignTextNone
	}
	for _, point := range in.Points {
		if point.Ref != "" {
			return ForeignTextExternal
		}
	}
	return ForeignTextNone
}
