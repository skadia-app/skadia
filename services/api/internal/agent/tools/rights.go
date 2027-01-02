package tools

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// ToolRights declares whose data a tool touches. A call is allowed only when
// every area it needs is readable. An undeclared tool is never allowed.
//
// The area is the one whose personal data the tool reads. A tool that
// evaluates conditions over the rows of another area, or lists that area's
// rows in its result, needs that area too; a reference on a row of its own
// area does not count. A tool is public only when it reads nothing but map
// data or service status and takes no planning step with the user's profiles.
//
// These areas decide rights. Tool.Group sorts tools for models with a small
// context window and must stay independent of them.
type ToolRights struct {
	// Upload requires a change right that can use at least one format.
	Upload bool
	// Areas are all needed. The first one is the group in the settings.
	Areas []agent.ReadScope
	// Property names the argument that decides the area of a call; ByValue
	// maps each value of its enum to an area. Used instead of Areas.
	Property string
	ByValue  map[string]agent.ReadScope
}

// Declared reports whether the rights name at least one area.
func (r ToolRights) Declared() bool {
	return len(r.Areas) > 0 || len(r.ByValue) > 0
}

// areasFor returns the areas of one call. ok is false when the arguments do
// not decide it.
func (r ToolRights) areasFor(args json.RawMessage) (areas []agent.ReadScope, ok bool) {
	if len(r.ByValue) == 0 {
		return r.Areas, len(r.Areas) > 0
	}
	var in map[string]any
	if json.Unmarshal(args, &in) != nil {
		return nil, false
	}
	value, _ := in[r.Property].(string)
	area, ok := r.ByValue[value]
	return []agent.ReadScope{area}, ok
}

// missing returns the areas a call needs and rights does not grant. ok is true
// when nothing is missing. listing asks for the tool as a whole: one readable
// area is enough when the arguments decide it.
func (r ToolRights) missing(rights agent.AccessRights, args json.RawMessage, listing bool) (areas []agent.ReadScope, ok bool) {
	if r.Upload && len(agent.UploadFormats(rights)) == 0 {
		return nil, false
	}
	if listing && len(r.ByValue) > 0 {
		for _, value := range slices.Sorted(maps.Keys(r.ByValue)) {
			if rights.CanRead(r.ByValue[value]) {
				return nil, true
			}
			areas = append(areas, r.ByValue[value])
		}
		return areas, false
	}
	needed, ok := r.areasFor(args)
	if !ok {
		return nil, false
	}
	for _, area := range needed {
		if !rights.CanRead(area) {
			areas = append(areas, area)
		}
	}
	return areas, len(areas) == 0
}

func rightsIn(areas ...agent.ReadScope) ToolRights { return ToolRights{Areas: areas} }

// RequiredAreas returns every area a tool needs: its own and those of the
// tools it depends on, in display order. Tools with an area per call have
// none.
func (r *Registry) RequiredAreas(name string) []agent.ReadScope {
	needed := map[agent.ReadScope]bool{}
	for _, tool := range append([]string{name}, r.RequiresClosure(name)...) {
		if t := r.tools[tool]; t != nil {
			for _, area := range t.Rights.Areas {
				needed[area] = true
			}
		}
	}
	out := []agent.ReadScope{}
	for _, scope := range agent.ReadScopes() {
		if needed[scope.ID] {
			out = append(out, scope.ID)
		}
	}
	return out
}

// WriteTools lists the write tools of the assistant by area and name.
func (r *Registry) WriteTools() []agent.WriteToolInfo {
	out := []agent.WriteToolInfo{}
	for _, scope := range agent.ReadScopes() {
		for _, name := range r.sortedNames() {
			tool := r.tools[name]
			if tool.Audience == AudienceExternal || tool.Permission == PermissionRead || len(tool.Rights.Areas) == 0 || tool.Rights.Areas[0] != scope.ID {
				continue
			}
			out = append(out, agent.WriteToolInfo{
				Name:                 name,
				Area:                 scope.ID,
				RequiresAreas:        r.RequiredAreas(name),
				Destructive:          tool.Permission == PermissionWriteDestructive,
				RequiresAdmin:        tool.RequiresAdmin,
				RequiredCapabilities: tool.RequiredCapabilities,
			})
		}
	}
	return out
}

// ExternalWrites lists the changes a program outside of Skadia can make, by
// area and name.
func (r *Registry) ExternalWrites() []agent.ExternalWriteInfo {
	out := []agent.ExternalWriteInfo{}
	for _, scope := range agent.ReadScopes() {
		for _, name := range r.sortedNames() {
			tool := r.tools[name]
			if tool.Permission == PermissionRead || tool.externalArea() != scope.ID {
				continue
			}
			required := append(r.RequiredAreas(name), tool.ExternalWrite.ReadAreas...)
			areas := []agent.ReadScope{}
			for _, area := range agent.ReadScopes() {
				if slices.Contains(required, area.ID) {
					areas = append(areas, area.ID)
				}
			}
			out = append(out, agent.ExternalWriteInfo{
				Name: name, Area: scope.ID, RequiresAreas: areas, Approval: string(tool.externalApproval()),
				RequiredCapabilities: tool.RequiredCapabilities,
			})
		}
	}
	return out
}
