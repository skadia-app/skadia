package tools

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const frontendSource = "../../../../../frontend/src"

// The settings show every scope and write tool of the catalog with a text of
// their own in every language.
func TestRightsHaveTextsInEveryLanguage(t *testing.T) {
	reg := catalogTestRegistry()
	files, err := filepath.Glob(filepath.Join(frontendSource, "i18n/locales/*.json"))
	if err != nil || len(files) != 5 {
		t.Fatalf("locale files = %v, %v; want 5", files, err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var locale struct {
			Components struct {
				AgentRights struct {
					Scopes map[string]struct{ Label, Description string }
					Tools  map[string]string
				}
			}
		}
		if err := json.Unmarshal(raw, &locale); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		texts, name := locale.Components.AgentRights, filepath.Base(file)
		for _, scope := range agent.ReadScopes() {
			if text := texts.Scopes[string(scope.ID)]; text.Label == "" || text.Description == "" {
				t.Errorf("%s: scope %s has no label or description", name, scope.ID)
			}
		}
		for _, tool := range allWriteToolNames(reg) {
			if texts.Tools[tool] == "" {
				t.Errorf("%s: write tool %s has no text", name, tool)
			}
		}
		if len(texts.Scopes) != len(agent.ReadScopes()) || len(texts.Tools) != len(allWriteToolNames(reg)) {
			t.Errorf("%s: %d scopes and %d tools have texts, some of them no longer exist", name, len(texts.Scopes), len(texts.Tools))
		}
	}
}

// The catalog of the server is the only list of write tools. A frontend file
// with two or more of their names has started its own.
func TestFrontendKeepsNoListOfWriteTools(t *testing.T) {
	// Builds the sentence of a confirmation for tools with special parameters.
	exempt := filepath.Join(frontendSource, "components/chat/writeSummary.ts")
	names := allWriteToolNames(catalogTestRegistry())
	scanned := 0
	err := filepath.WalkDir(frontendSource, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "locales" || entry.Name() == "__tests__" {
				return filepath.SkipDir
			}
			return nil
		}
		if path == exempt || strings.Contains(entry.Name(), ".test.") || !slices.Contains([]string{".ts", ".tsx"}, filepath.Ext(path)) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		var found []string
		for _, name := range names {
			if strings.Contains(string(raw), name) {
				found = append(found, name)
			}
		}
		if len(found) > 1 {
			t.Errorf("%s names the write tools %v; use the rights catalog", path, found)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("only %d frontend files scanned, the path is out of date", scanned)
	}
}
