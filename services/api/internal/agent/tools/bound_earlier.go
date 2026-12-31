package tools

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// The formats in which changes to many recordings were requested before they
// referred to a preview. They only match a repeated call with its entry.

const earlierSelectionSchema = `{
  "type": "object",
  "properties": {
    "activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "maxItems": 5000},
    "sport_query": {"type": "string"},
    "sport_type": {"type": "string"},
    "sub_type": {"type": "string"},
    "days": {"type": "integer", "minimum": 1},
    "date_from": {"type": "string", "format": "date"},
    "date_to": {"type": "string", "format": "date"},
    "min_distance_km": {"type": "number", "minimum": 0},
    "max_distance_km": {"type": "number", "minimum": 0},
    "title_search": {"type": "string"},
    "gear_id": {"type": "string", "format": "uuid"},
    "tag_name": {"type": "string"},
    "is_electric": {"type": "boolean"},
    "is_indoor": {"type": "boolean"},
    "is_virtual": {"type": "boolean"},
    "is_commute": {"type": "boolean"},
    "all_history": {"type": "boolean"}
  },
  "additionalProperties": false
}`

var earlierBulkTagSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tag_name": {"type": "string", "minLength": 1},
    "mode": {"type": "string", "enum": ["add", "remove"]},
    "selection": ` + earlierSelectionSchema + `
  },
  "required": ["tag_name", "mode", "selection"],
  "additionalProperties": false
}`)

type earlierBulkTag struct {
	TagName   string                    `json:"tag_name"`
	Mode      string                    `json:"mode"`
	Selection activitySelectionCriteria `json:"selection"`
}

// earlierBulkTagRequest also reads the entry, which held the selection next to
// what the preparation had added.
func earlierBulkTagRequest(raw json.RawMessage) (json.RawMessage, error) {
	var in earlierBulkTag
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	normalized, err := normalizeSelectionInput(in.Selection)
	if err != nil {
		return nil, err
	}
	if !hasExplicitActivitySelection(normalized) {
		return nil, errors.New("entry without a selection")
	}
	in.TagName = strings.TrimSpace(in.TagName)
	in.Selection.ActivityIDs, in.Selection.GearID = normalized.ActivityIDs, normalized.GearID
	slices.Sort(in.Selection.ActivityIDs)
	return json.Marshal(in)
}

var earlierBatchGearSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "gear_id": {"type": "string", "format": "uuid"},
    "role_key": {"type": "string", "enum": ["primary"]},
    "activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "maxItems": 5000},
    "selection": ` + earlierSelectionSchema + `
  },
  "required": ["gear_id", "role_key"],
  "additionalProperties": false
}`)

var earlierRecomputeSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_ids": {"type": "array", "minItems": 1, "maxItems": 5000, "items": {"type": "string", "format": "uuid"}},
    "scope": ` + recomputeScopeSchema + `
  },
  "required": ["activity_ids"],
  "additionalProperties": false
}`)

func earlierRecomputeRequest(raw json.RawMessage) (json.RawMessage, error) {
	var in preparedRecompute
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	in.ActivityIDs, in.Scope = dedupeNonEmpty(in.ActivityIDs), recomputeScope(in.Scope)
	if len(in.ActivityIDs) == 0 {
		return nil, errors.New("entry without activity_ids")
	}
	slices.Sort(in.ActivityIDs)
	return json.Marshal(in)
}
