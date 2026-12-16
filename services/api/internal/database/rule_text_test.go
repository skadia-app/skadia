package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestApplyRuleTextHonorsManualEdits(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	owner := rulesSafetyUser(t, pool)
	id := rulesSafetyActivity(t, pool, owner)
	if _, err := pool.Exec(ctx, `UPDATE activities SET title='Tour',title_is_manual=true,description='  ' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var changes RuleChanges
	edit := rules.TextEdit{Text: "Road"}
	if _, changed, err := db.ApplyRuleText(ctx, owner, id, "prepend_title", edit, &changes); err != nil || changed || changes.FilePath || changes.Sidecar {
		t.Fatal("manual title", changes, err)
	}
	edit.OverwriteManual = true
	got, changed, err := db.ApplyRuleText(ctx, owner, id, "prepend_title", edit, &changes)
	if err != nil || !changed || got != "Road Tour" || !changes.FilePath || !changes.Sidecar {
		t.Fatal(got, changed, changes, err)
	}
	if _, changed, err := db.ApplyRuleText(ctx, owner, id, "prepend_title", edit, nil); err != nil || changed {
		t.Fatal("duplicate prefix", err)
	}
	// Only the first writer may fill an empty description.
	results := make(chan bool, 2)
	for _, text := range []string{"First", "Second"} {
		go func() {
			var flags RuleChanges
			_, changed, err := db.ApplyRuleText(ctx, owner, id, "set_description", rules.TextEdit{Text: text, OnlyIfEmpty: true}, &flags)
			if err != nil || flags.Sidecar != changed || flags.FilePath {
				t.Errorf("%v %v %v", changed, flags, err)
			}
			results <- changed
		}()
	}
	first, second := <-results, <-results
	if first == second {
		t.Fatal("expected exactly one description write")
	}
	if _, changed, err := db.ApplyRuleText(ctx, owner, id, "set_description", rules.TextEdit{Text: "Override"}, nil); err != nil || !changed {
		t.Fatal("explicit replacement", err)
	}
}
