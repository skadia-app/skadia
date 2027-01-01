package tools

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// ToolGroup is the part of the tool directory a tool stands in. Groups help a
// model with a small context window to find tools; they decide no rights.
type ToolGroup string

const (
	GroupActivities      ToolGroup = "activities"
	GroupRouting         ToolGroup = "routing"
	GroupSegments        ToolGroup = "segments"
	GroupGear            ToolGroup = "gear"
	GroupDocumentsPhotos ToolGroup = "documents_photos"
	GroupHealthTraining  ToolGroup = "health_training"
	GroupAutomationTags  ToolGroup = "automation_tags"
	GroupGeo             ToolGroup = "geo"
	GroupCapabilities    ToolGroup = "capabilities"
	// GroupOther holds the tools that work across groups. The assistant's
	// overview of its capabilities leaves them out.
	GroupOther ToolGroup = "other"
)

// toolGroups lists the groups in directory order.
var toolGroups = []agent.ToolArea{
	{Name: string(GroupActivities), Description: "Owned activity search, details, records, statistics, time series, comparisons, and activity selections."},
	{Name: string(GroupRouting), Description: "Place resolution, air-line distance, route coverage diagnostics, route previews, goal route suggestions, terrain, and weather context."},
	{Name: string(GroupSegments), Description: "Segment existence, efforts, records, and segment filters."},
	{Name: string(GroupGear), Description: "Gear lookup, stats, activity assignment, documents, components, service history, and maintenance status."},
	{Name: string(GroupDocumentsPhotos), Description: "Search extracted document text and photo content when the user has enabled those data surfaces."},
	{Name: string(GroupHealthTraining), Description: "Health status, training load, analytics summaries, and trend-oriented aggregate reads."},
	{Name: string(GroupAutomationTags), Description: "Tag and automation-rule management with previewed writes."},
	{Name: string(GroupGeo), Description: "Stored geographic features and activity geographic context."},
	{Name: string(GroupCapabilities), Description: "Assistant tool and service capability discovery."},
	{Name: string(GroupOther), Description: "Other registered tools."},
}

// queryAreaDescription replaces the description of the group that holds the
// query tool while that tool is available.
const queryAreaDescription = "Read-only SQL queries and other registered tools."

// ToolGroups returns the groups in directory order.
func ToolGroups() []agent.ToolArea { return slices.Clone(toolGroups) }

func (g ToolGroup) known() bool {
	return slices.ContainsFunc(toolGroups, func(group agent.ToolArea) bool { return group.Name == string(g) })
}

// Audience says for which accesses a tool exists. It is no right: nobody can
// grant a tool to an access it was not made for.
type Audience string

const (
	// AudienceEveryone is the default: the assistant and external accesses.
	AudienceEveryone Audience = ""
	// AudienceChat is for tools that lead nowhere without the chat.
	AudienceChat Audience = "chat"
	// AudienceExternal is for tools the assistant must not see.
	AudienceExternal Audience = "external"
)

func (a Audience) known() bool {
	return a == AudienceEveryone || a == AudienceChat || a == AudienceExternal
}

// includes reports whether the tool exists for an access.
func (a Audience) includes(access agent.AccessRef) bool {
	if access == (agent.AccessRef{}) {
		return false
	}
	switch a {
	case AudienceEveryone:
		return true
	case AudienceChat:
		return access.IsAssistant()
	case AudienceExternal:
		return !access.IsAssistant()
	default:
		return false
	}
}

// undescribed names what the description of a tool lacks. A tool with a gap is
// never allowed, and TestEveryToolIsDescribed fails.
func (t *Tool) undescribed() []string {
	var missing []string
	for _, fact := range []struct {
		name string
		ok   bool
	}{
		{"group", t.Group.known()},
		{"audience", t.Audience.known()},
		{"rights", t.Rights.Declared()},
		{"foreign text", t.ForeignText.Valid()},
		{"impact", t.Permission == PermissionRead || t.Impact.Classified()},
	} {
		if !fact.ok {
			missing = append(missing, fact.name)
		}
	}
	return missing
}
