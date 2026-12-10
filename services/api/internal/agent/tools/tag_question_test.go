package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestTagNotFoundQuestionCarriesCodeParams(t *testing.T) {
	question, params := tagNotFoundQuestion(json.RawMessage(`{"tag_name":" Intervals "}`))
	if params[agent.ParamObject] != agent.MissingObjectTag || params[agent.ParamName] != "Intervals" {
		t.Fatalf("params = %v, want object tag and name Intervals", params)
	}
	if !strings.Contains(question, `"Intervals"`) || !strings.HasSuffix(question, "?") {
		t.Fatalf("question = %q, want English question naming the tag", question)
	}

	question, params = tagNotFoundQuestion(json.RawMessage(`{}`))
	if _, ok := params[agent.ParamName]; ok || params[agent.ParamObject] != agent.MissingObjectTag {
		t.Fatalf("params = %v, want object only", params)
	}
	if question == "" {
		t.Fatal("question is empty")
	}
}
