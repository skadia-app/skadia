package automation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// segmentRuleTest has a rider with a tag and somebody else who owns segments.
type segmentRuleTest struct {
	t                 *testing.T
	ctx               context.Context
	db                *database.DB
	owner, rider, tag string
}

func newSegmentRuleTest(t *testing.T) segmentRuleTest {
	db, ctx := openAutomationTestDB(t)
	f := segmentRuleTest{t: t, ctx: ctx, db: db, owner: insertAutomationTestUser(t, db, ctx), rider: insertAutomationTestUser(t, db, ctx), tag: uuid.NewString()}
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE user_id = ANY($1)`, `DELETE FROM segments WHERE created_by = ANY($1)`,
			`DELETE FROM object_access_scopes WHERE owner_user_id = ANY($1)`, `DELETE FROM users WHERE id = ANY($1)`} {
			if _, err := db.Pool.Exec(context.Background(), sql, []string{f.owner, f.rider}); err != nil {
				t.Error(err)
			}
		}
	})
	f.exec(`INSERT INTO tags (id, user_id, name) VALUES ($1, $2, 'Test tag')`, f.tag, f.rider)
	return f
}

func (f segmentRuleTest) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Pool.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f segmentRuleTest) segment() string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test climb', 'bike', 'standard', 'public')`, id, f.owner)
	f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $1, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $2)`, id, f.owner)
	return id
}

// ride stores an activity of the rider with an effort on the segment.
func (f segmentRuleTest) ride(segment string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, file_hash, visibility, enrichment_status)
		VALUES ($1::uuid, $2, 'cycling', now(), $1::text, 'private', 'complete')`, id, f.rider)
	f.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s) VALUES ($1, $1, $2, $3, now(), 100)`, segment, id, f.rider)
	return id
}

func onSegment(segment string) json.RawMessage {
	return json.RawMessage(`[{"field":"has_segment_effort","op":"eq","value":"` + segment + `"}]`)
}

// create stores a rule that tags the rides on the segment.
func (f segmentRuleTest) create(segment string) (*model.AutomationRule, error) {
	return f.db.CreateRule(f.ctx, f.rider, &model.AutomationRuleCreate{Name: "Test rule", TriggerEvent: "on_enrichment_complete", Conditions: onSegment(segment),
		Actions: json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + f.tag + `"}}]`)})
}

// A rule that names a segment of somebody else keeps running and can be saved
// again while that account is marked as deleted, because the efforts there are
// still stored. A new reference to the segment is refused like one to a
// segment that does not exist.
func TestRuleOnSegmentOfDeletedAccount(t *testing.T) {
	f := newSegmentRuleTest(t)
	db, ctx := f.db, f.ctx
	used, other := f.segment(), f.segment()
	rule, err := f.create(used)
	if err != nil {
		t.Fatal(err)
	}
	tagged := func() bool {
		t.Helper()
		activity := f.ride(used)
		if _, err := ApplyRulesToActivity(ctx, db, activity, f.rider, []model.AutomationRule{*rule}, Enriched); err != nil {
			t.Fatal(err)
		}
		var tags []string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(array_agg(tag_id::text), '{}') FROM activity_tags WHERE activity_id = $1`, activity).Scan(&tags); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(tags, f.tag)
	}
	save := func(segmentID string) error {
		value := onSegment(segmentID)
		saved, err := db.UpdateRule(ctx, rule.ID, f.rider, &model.AutomationRuleUpdate{Conditions: &value})
		if err == nil && strings.Contains(string(saved.Conditions), "Test climb") {
			t.Error("the saved rule names the segment")
		}
		return err
	}

	if !tagged() {
		t.Fatal("the rule does not run while the account is active")
	}
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.owner)
	if !tagged() {
		t.Error("the rule does not run while the account is deleted")
	}
	if err := save(used); err != nil {
		t.Errorf("the unchanged rule cannot be saved: %v", err)
	}
	_, created := f.create(used)
	for what, err := range map[string]error{"changed to another segment": save(other), "new": created} {
		if !errors.Is(err, database.ErrRuleReference) || strings.Contains(err.Error(), "Test climb") {
			t.Errorf("rule %s: error %v, want an invalid reference without a name", what, err)
		}
	}
	f.exec(`UPDATE segments SET visibility = 'private' WHERE id = $1`, used)
	if tagged() {
		t.Error("the rule runs on a segment that is private")
	}
	if err := save(used); !errors.Is(err, database.ErrRuleReference) {
		t.Errorf("rule on a private segment saved, error %v", err)
	}
}
