package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A check that could not read the database says nothing about the rule, so the
// merge fails as a whole instead of naming the rule as an obstacle.
func TestMergeTagReportsFailedRuleChecks(t *testing.T) {
	seed, owner := newTagLifecycleTestEnv(t)
	source := rulesSafetyTag(t, seed.Pool, owner, "Old", false)
	target := rulesSafetyTag(t, seed.Pool, owner, "New", false)
	commute := rulesSafetyTag(t, seed.Pool, owner, "Pendeln", true)
	hasSource := `[{"field":"has_tag","op":"eq","value":"` + source + `"}]`
	if _, err := seed.CreateRule(t.Context(), owner, &model.AutomationRuleCreate{
		Name: "Plain", TriggerEvent: "on_import", Conditions: json.RawMessage(hasSource), Actions: json.RawMessage(addTagAction(source)),
	}); err != nil {
		t.Fatal(err)
	}
	system := insertSystemRule(t, seed.Pool, owner, "commute_auto", addTagAction(commute), nil)
	if _, err := seed.Pool.Exec(t.Context(), `UPDATE automation_rules SET conditions=$2::jsonb WHERE id=$1`, system, hasSource); err != nil {
		t.Fatal(err)
	}
	ctx := dbaccount.As(t.Context(), owner)
	for name, query := range map[string]string{
		"system tags":      "SELECT lower(id::text), system_code FROM tags",
		"condition target": "SELECT COALESCE(category,''), COALESCE(system_code,''), is_system FROM tags",
		"action target":    "SELECT COUNT(*) FROM tags WHERE user_id = $1 AND id = ANY",
		"commute tag":      "SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_commute'",
	} {
		t.Run(name, func(t *testing.T) {
			pool, accounts := strict.Open(t, testdb.FailQueries(query))
			db := &DB{Pool: pool, Accounts: accounts}
			if preview, err := db.GetTagMergePreview(ctx, owner, target, source); !errors.Is(err, context.Canceled) {
				t.Errorf("preview %+v, error %v; want the database error", preview, err)
			}
			_, err := db.MergeTagWithResult(ctx, target, source, owner)
			if _, conflict := errors.AsType[*TagMergeConflictError](err); conflict || !errors.Is(err, context.Canceled) {
				t.Errorf("merge: %v; want the database error", err)
			}
		})
	}
	if _, err := strictDB(t).MergeTagWithResult(ctx, target, source, owner); err != nil {
		t.Fatalf("merge with a working database: %v", err)
	}
}
