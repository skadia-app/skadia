package tools

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReplayNeverCoversChatPrefsReaders pins the tools whose results are
// never replayed: tool handlers that read the user's chat preferences return
// content that depends on a data-sharing setting. A new GetChatPrefs reader
// in this package fails the count below until it is reviewed and the list is
// updated.
func TestReplayNeverCoversChatPrefsReaders(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	var never []string
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Replay == ReplayNever {
			never = append(never, tool.Name)
		}
	}
	slices.Sort(never)
	want := []string{"get_gear_documents", "search_documents"}
	if !slices.Equal(never, want) {
		t.Fatalf("tools with ReplayNever = %v, want %v", never, want)
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	readers := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		readers += strings.Count(string(raw), "CanRead(agent.ScopeDocumentsText)")
	}
	if readers != 2 {
		t.Fatalf("tools that check the right to document text = %d, want 2; check whether the new reader needs Replay: ReplayNever", readers)
	}
}
