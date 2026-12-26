package eval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestTagRefusalsReachModelWithinBudget(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	db := &database.DB{Pool: pool}
	ctx := t.Context()
	electric, _, err := database.EnsureSystemTagTx(ctx, pool, seed.UserID, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	const marker = "internal-rule-marker-415"
	if _, err := db.CreateRule(ctx, seed.UserID, &model.AutomationRuleCreate{
		Name: marker, TriggerEvent: "on_import", Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`), ConditionsLogic: "and",
		Actions: fmt.Appendf(nil, `[{"action":"set_electric","params":{"electric":false}},{"action":"add_tag","params":{"tag_id":%q}}]`, seed.Brick),
	}); err != nil {
		t.Fatal(err)
	}
	reg := newFixtureRegistry()
	runtime := productionRuntime(reg, writeSettings(reg)["writes_on_all"])
	runtime.Deps.DB = db
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	merge := func(source, target string) string {
		return fmt.Sprintf(`{"source_tag_id":%q,"target_tag_id":%q}`, source, target)
	}
	for _, tc := range []struct{ name, args, reason string }{
		{"delete_tag", fmt.Sprintf(`{"tag_id":%q}`, electric), "System tags cannot be deleted"},
		{"merge_tags", merge(electric, seed.Brick), "A system tag cannot be the source"},
		{"merge_tags", merge(seed.Brick, electric), "An automation rule prevents this merge"},
		{"merge_tags", merge(seed.Brick, strings.ToUpper(seed.Brick)), "Source and target tags must differ"},
	} {
		reply, event := activityReply(t, runtime, seed.UserID, tc.name, tc.args, 1)
		if event.ReasonCode != "invalid_input" || event.Outcome != agent.OutcomeFailed || !strings.Contains(reply, tc.reason) || !strings.Contains(reply, `"reason_code":"invalid_input"`) || utf8.RuneCountInString(reply) > 200 || strings.Contains(reply+event.Summary+logs.String(), marker) {
			t.Errorf("%s: reply=%s event=%+v logs=%s", tc.reason, reply, event, logs.String())
		}
	}
}
