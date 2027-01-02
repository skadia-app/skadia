package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

var updateToolOverview = flag.Bool("update-tools", false, "rewrite testdata/tools.txt")

func TestEveryToolIsDescribed(t *testing.T) {
	reg := catalogTestRegistry()
	ungrouped := []string{"resolve_entity", "run_sql", "describe_sql"}
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if missing := tool.undescribed(); len(missing) > 0 {
			t.Errorf("tool %s does not say its %s", name, strings.Join(missing, ", "))
		}
		if tool.Group == GroupOther && !slices.Contains(ungrouped, name) {
			t.Errorf("tool %s stands in no group", name)
		}
		// Whoever may use a read must also have the tools it relies on.
		for _, dep := range reg.RequiresClosure(name) {
			if d, ok := reg.Get(dep); ok && tool.Permission == PermissionRead && d.Audience != AudienceEveryone && d.Audience != tool.Audience {
				t.Errorf("%s exists for more accesses than %s, which it depends on", name, dep)
			}
		}
	}
}

// TestUndescribedToolIsNeverAllowed takes away one fact after the other, from
// the tool itself and from a tool it depends on.
func TestUndescribedToolIsNeverAllowed(t *testing.T) {
	for _, tc := range []struct {
		lacks string
		spoil func(*Tool)
	}{
		{"", func(*Tool) {}},
		{"group", func(tool *Tool) { tool.Group = "" }},
		{"group", func(tool *Tool) { tool.Group = "gaer" }},
		{"audience", func(tool *Tool) { tool.Audience = "nobody" }},
		{"rights", func(tool *Tool) { tool.Rights = ToolRights{} }},
		{"foreign text", func(tool *Tool) { tool.ForeignText = "" }},
		{"impact", func(tool *Tool) { tool.Impact = Impact{} }},
	} {
		for _, spoilt := range []string{"change", "base"} {
			if tc.lacks == "impact" && spoilt == "base" {
				continue
			}
			reg, calls := NewRegistry(), 0
			reg.Register(countedRead("base", &calls))
			change := testWriteTool("change", nil)
			change.Requires = []string{"base"}
			reg.Register(change)
			tool, _ := reg.Get(spoilt)
			tc.spoil(tool)

			gateway := NewGateway(reg, &Deps{Access: grantedAccess("change")})
			catalog, err := gateway.Catalog(t.Context(), agent.ToolCatalogRequest{Access: agent.Assistant(), UserID: "user"})
			if err != nil {
				t.Fatal(err)
			}
			callErr := gateway.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), UserID: "user", ToolName: "change", Args: json.RawMessage(`{"id":"1"}`)})
			if tc.lacks == "" {
				if !offers(catalog, "change") || callErr != nil {
					t.Fatalf("a complete tool is refused: %v, %v", catalog.Unavailable, callErr)
				}
				continue
			}
			if offers(catalog, "change") || !errors.Is(callErr, agent.ErrUnknownTool) || !strings.Contains(fmt.Sprint(callErr), tc.lacks) {
				t.Errorf("%s without %s: offered %v, error %v", spoilt, tc.lacks, offers(catalog, "change"), callErr)
			}
		}
	}
}

func countedRead(name string, calls *int) *Tool {
	return &Tool{
		Name: name, Group: GroupOther, Rights: rightsIn(agent.ScopePublic), ForeignText: ForeignTextNone,
		Description: "Read something", InputSchema: json.RawMessage(`{"type":"object"}`), Permission: PermissionRead,
		ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
			*calls++
			return map[string]any{"status": "ok"}, nil
		},
	}
}

// TestToolsExistForTheirAudience: what was made for one kind of access is
// neither offered nor run for the other, and the assistant's overview names
// nothing that only others have.
func TestToolsExistForTheirAudience(t *testing.T) {
	external := agent.ExternalAccess("00000000-0000-4000-8000-0000000000a1")
	reg := NewRegistry()
	calls := map[string]*int{}
	for name, audience := range map[string]Audience{"for_everyone": AudienceEveryone, "for_chat": AudienceChat, "for_external": AudienceExternal} {
		calls[name] = new(int)
		tool := countedRead(name, calls[name])
		tool.Audience, tool.Group = audience, GroupGeo
		reg.Register(tool)
	}
	settings := defaultSettings()
	gateway := NewGateway(reg, &Deps{Access: func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil }})
	for _, tc := range []struct {
		access agent.AccessRef
		name   string
		want   bool
	}{
		{agent.Assistant(), "for_everyone", true}, {agent.Assistant(), "for_chat", true}, {agent.Assistant(), "for_external", false},
		{external, "for_everyone", true}, {external, "for_chat", false}, {external, "for_external", true},
	} {
		*calls[tc.name] = 0
		catalog, err := gateway.Catalog(t.Context(), agent.ToolCatalogRequest{Access: tc.access, UserID: "user"})
		if err != nil {
			t.Fatal(err)
		}
		if offers(catalog, tc.name) != tc.want || !tc.want && catalog.Unavailable[tc.name] != agent.ToolUnavailableNotForAccess {
			t.Errorf("%s offered to %s: %v, reason %q", tc.name, tc.access, offers(catalog, tc.name), catalog.Unavailable[tc.name])
		}
		out, err := gateway.Read(t.Context(), ReadRequest{Access: tc.access, UserID: "user", ToolName: tc.name, Args: json.RawMessage(`{}`)})
		if (err == nil) != tc.want || (*calls[tc.name] == 1) != tc.want {
			t.Errorf("%s called by %s: ran %d times, error %v", tc.name, tc.access, *calls[tc.name], err)
		}
		if !tc.want && (!errors.Is(err, agent.ErrToolNotForAccess) || out.Result.Reason != agent.ReasonToolUnavailable) {
			t.Errorf("%s called by %s: %v, reason %q", tc.name, tc.access, err, out.Result.Reason)
		}
	}
	raw, _ := json.Marshal(reg.CapabilityManifest(agent.NewAccessRights(settings), agent.ProfileResolution{}))
	if manifest := string(raw); strings.Contains(manifest, "for_external") || !strings.Contains(manifest, "for_chat") || !strings.Contains(manifest, "for_everyone") {
		t.Errorf("overview of the assistant: %s", manifest)
	}
}

// TestToolOverview keeps the readable list of all tools. A changed right, kind
// of text or impact then shows up in the diff of a change.
func TestToolOverview(t *testing.T) {
	const path = "testdata/tools.txt"
	got := toolOverview(catalogTestRegistry())
	if *updateToolOverview {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the tools differ from %s. Check the change, then run: go test ./internal/agent/tools -run TestToolOverview -update-tools\n%s", path, firstDifference(string(want), got))
	}
}

func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range max(len(w), len(g)) {
		a, b := "", ""
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return "- " + a + "\n+ " + b
		}
	}
	return ""
}

func toolOverview(reg *Registry) string {
	var b strings.Builder
	b.WriteString("# Written by TestToolOverview from the descriptions of the tools.\n" +
		"# tool | kind | for | rights | foreign text | impact of a write | depends on | from outside\n")
	for _, group := range ToolGroups() {
		fmt.Fprintf(&b, "\n%s\n", group.Name)
		for _, name := range reg.Names() {
			tool, _ := reg.Get(name)
			if string(tool.Group) != group.Name {
				continue
			}
			kind := "read"
			switch {
			case tool.Permission == PermissionWriteSafe:
				kind = "write"
			case tool.Permission == PermissionWriteDestructive:
				kind = "destructive write"
			case tool.isPreview():
				kind = "preview"
			}
			if tool.RequiresAdmin {
				kind += " for administrators"
			}
			foreign := string(tool.ForeignText)
			if tool.ForeignTextFor != nil {
				foreign += " unless the arguments rule it out"
			}
			fmt.Fprintln(&b, strings.Join([]string{
				"  " + name, kind, cmp.Or(string(tool.Audience), "everyone"), rightsText(tool.Rights), foreign,
				impactText(tool), cmp.Or(strings.Join(tool.Requires, ", "), "-"), outsideText(tool),
			}, " | "))
		}
	}
	return b.String()
}

// outsideText says what differs for external accesses.
func outsideText(tool *Tool) string {
	var out []string
	if tool.ExternalDescription != "" {
		out = append(out, "own description")
	}
	if tool.RunsAlone {
		out = append(out, "one at a time")
	}
	return cmp.Or(strings.Join(out, ", "), "-")
}

func rightsText(rights ToolRights) string {
	if rights.Upload {
		return "upload for enabled imports"
	}
	var out []string
	for _, area := range rights.Areas {
		out = append(out, string(area))
	}
	for _, value := range slices.Sorted(maps.Keys(rights.ByValue)) {
		out = append(out, fmt.Sprintf("%s for %s=%s", rights.ByValue[value], rights.Property, value))
	}
	return strings.Join(out, ", ")
}

func impactText(tool *Tool) string {
	if tool.Permission == PermissionRead {
		return "-"
	}
	out := map[ObjectScope]string{ObjectsOne: "one object", ObjectsMany: "several objects", ObjectsDynamic: "counted objects"}[tool.Impact.Objects]
	switch {
	case tool.Impact.Broad:
		out += ", broad"
	case tool.Impact.BroadWhen != nil:
		out += ", broad for some arguments"
	}
	return out
}
