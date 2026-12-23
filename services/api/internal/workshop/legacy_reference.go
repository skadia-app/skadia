package workshop

import (
	"fmt"
	"strings"
)

// legacyIDPrefix marks journal identities of records the takeover imported.
// Native identities are operation IDs, which survive an archive restore.
const legacyIDPrefix = "legacy:"

// Source tables of imported records. Journals and archives store the names.
// An imported gear is referred to by its target kind.
const (
	legacyComponent      = "gear_components"
	legacyLocation       = "component_assignments"
	legacySwap           = "gear_component_swap_events"
	legacyInterval       = "gear_service_intervals"
	legacyEvent          = "gear_service_events"
	legacyDocument       = "gear_documents"
	legacyRotationGroup  = "chain_rotation_groups"
	legacyRotationMember = "chain_rotation_members"
)

// Kinds of references to other records than the ones the takeover imported.
const (
	operationRecord = "operation"
	activityRecord  = "activity"
)

// LegacyReference names an imported record. Kind is its source table.
type LegacyReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// JournalID is the stable identity the journal refers to the record by:
// "legacy:<id>" for a task and "legacy:<table>:<id>" for a cost posting.
func (r LegacyReference) JournalID() string {
	if r.Kind == legacyInterval {
		return legacyIDPrefix + r.ID
	}
	return legacyIDPrefix + r.Kind + ":" + r.ID
}

// ParseLegacyID reads a journal identity. The reference is nil for a native
// one; an identity with the prefix that names no known record is an error.
func ParseLegacyID(id string) (*LegacyReference, error) {
	rest, ok := strings.CutPrefix(id, legacyIDPrefix)
	if !ok {
		return nil, nil
	}
	ref := LegacyReference{Kind: legacyInterval, ID: rest}
	if kind, key, qualified := strings.Cut(rest, ":"); qualified {
		if !legacyCostKind(kind) {
			return nil, fmt.Errorf("invalid legacy reference")
		}
		ref = LegacyReference{Kind: kind, ID: key}
	}
	if ref.ID == "" || strings.Contains(ref.ID, ":") {
		return nil, fmt.Errorf("invalid legacy reference")
	}
	return &ref, nil
}

// LegacyTaskID is the journal identity of an imported service interval.
func LegacyTaskID(intervalID string) string {
	return LegacyReference{Kind: legacyInterval, ID: intervalID}.JournalID()
}

// SourceTaskID is the identity older endpoints know a task by: the ID of the
// imported interval, or the journal identity of a native task.
func SourceTaskID(id string) string {
	if ref, err := ParseLegacyID(id); err == nil && ref != nil && ref.Kind == legacyInterval {
		return ref.ID
	}
	return id
}
