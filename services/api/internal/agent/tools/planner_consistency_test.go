package tools

import (
	"os"
	"regexp"
	"sort"
	"testing"
)

func TestWriteToolsSyncedAcrossRegistryCatalogAndFrontend(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	regWrites := map[string]bool{}
	for name, tool := range reg.tools {
		if tool.Permission != PermissionRead {
			regWrites[name] = true
		}
	}
	if len(regWrites) != 28 {
		t.Fatalf("registered write tool count = %d, want 28", len(regWrites))
	}

	// 1. Parse chatWriteToolCatalog from internal/handler/chat.go.
	chatSrc, err := os.ReadFile("../../handler/chat.go")
	if err != nil {
		t.Fatalf("read internal/handler/chat.go: %v", err)
	}
	catalogBlockRe := regexp.MustCompile(`(?s)var chatWriteToolCatalog = map\[string\]bool\{(.*?)\n\}`)
	catalogMatch := catalogBlockRe.FindSubmatch(chatSrc)
	if len(catalogMatch) < 2 {
		t.Fatal("chatWriteToolCatalog block not found in internal/handler/chat.go")
	}
	keyRe := regexp.MustCompile(`"([a-z0-9_]+)":\s*true`)
	catalogWrites := map[string]bool{}
	for _, m := range keyRe.FindAllSubmatch(catalogMatch[1], -1) {
		catalogWrites[string(m[1])] = true
	}
	assertExactStringSetMatch(t, "Registry vs chatWriteToolCatalog", regWrites, catalogWrites)

	// 2. Parse WRITE_TOOL_GROUPS from frontend/src/components/ChatWriteToolSettings.tsx.
	feSrc, err := os.ReadFile("../../../../../frontend/src/components/ChatWriteToolSettings.tsx")
	if err != nil {
		t.Fatalf("read ChatWriteToolSettings.tsx: %v", err)
	}
	groupsBlockRe := regexp.MustCompile(`(?s)export const WRITE_TOOL_GROUPS: ToolGroup\[\] = \[(.*?)\n\]`)
	groupsMatch := groupsBlockRe.FindSubmatch(feSrc)
	if len(groupsMatch) < 2 {
		t.Fatal("WRITE_TOOL_GROUPS block not found in ChatWriteToolSettings.tsx")
	}
	feIDRe := regexp.MustCompile(`id:\s*'([a-z0-9_]+)'`)
	feWrites := map[string]bool{}
	for _, m := range feIDRe.FindAllSubmatch(groupsMatch[1], -1) {
		feWrites[string(m[1])] = true
	}
	assertExactStringSetMatch(t, "Registry vs ChatWriteToolSettings.tsx", regWrites, feWrites)
}

func assertExactStringSetMatch(t *testing.T, label string, want, got map[string]bool) {
	t.Helper()
	var missing, extra []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s mismatch: missing=%v extra=%v", label, missing, extra)
	}
}
