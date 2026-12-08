package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// germanLiteral matches text the model or the browser could read as a German
// sentence: umlauts, sharp s, or common German function words.
var germanLiteral = regexp.MustCompile(`[äöüÄÖÜß]|(?i)\b(und|nicht|keine?|wurde|werden|bitte|oder|eine?n?|für|fuer|mit|ist|sind|der|die|das|zum|zur|vom|komprimiert|gekuerzt|gekürzt|abgeschnitten)\b`)

// germanLiteralSkillDir holds the skill YAML files whose text is sent to the
// model; no line may look German.
const germanLiteralSkillDir = "../../../../config/agent/skills"

// germanLiteralCaps lists files that may keep German-looking string literals,
// with their exact counts. It is empty: no non-test file may contain any.
var germanLiteralCaps = map[string]int{}

// germanLiteralScanTargets are the packages and files whose text reaches the
// model or the browser.
var germanLiteralScanTargets = []string{".", "tools", "llmwire", "../handler/chat.go"}

func TestNoGermanLiteralsInAgentPackages(t *testing.T) {
	counts := map[string]int{}
	examples := map[string][]string{}
	for _, target := range germanLiteralScanTargets {
		for _, file := range goSourceFiles(t, target) {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", file, err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				lit, ok := node.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil || !germanLiteral.MatchString(value) {
					return true
				}
				counts[file]++
				if len(examples[file]) < 3 {
					examples[file] = append(examples[file], fset.Position(lit.Pos()).String()+": "+truncateForReport(value))
				}
				return true
			})
		}
	}
	files := make([]string, 0, len(counts))
	for file := range counts {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		limit := germanLiteralCaps[filepath.ToSlash(file)]
		if counts[file] > limit {
			t.Errorf("%s has %d German-looking string literals (allowed %d), e.g.\n  %s", file, counts[file], limit, strings.Join(examples[file], "\n  "))
		}
	}
	for file, limit := range germanLiteralCaps {
		if counts[file] < limit {
			t.Errorf("%s has %d German-looking string literals, below its cap %d: lower the cap", file, counts[file], limit)
		}
	}
}

// goSourceFiles returns the non-test Go files of a directory, or the file
// itself when target names one.
func goSourceFiles(t *testing.T, target string) []string {
	t.Helper()
	if strings.HasSuffix(target, ".go") {
		return []string{target}
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(target, name))
	}
	return files
}

func truncateForReport(value string) string {
	value = strings.ReplaceAll(value, "\n", " ")
	if len([]rune(value)) > 80 {
		return string([]rune(value)[:80]) + "..."
	}
	return value
}

func TestNoGermanTextInSkillFiles(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(germanLiteralSkillDir, "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no skill files found in %s", germanLiteralSkillDir)
	}
	count := 0
	var examples []string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if !germanLiteral.MatchString(line) {
				continue
			}
			count++
			if len(examples) < 5 {
				examples = append(examples, file+":"+strconv.Itoa(i+1)+": "+truncateForReport(strings.TrimSpace(line)))
			}
		}
	}
	if count != 0 {
		t.Errorf("skill files have %d German-looking lines (allowed 0), e.g.\n  %s", count, strings.Join(examples, "\n  "))
	}
}
