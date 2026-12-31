package automation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type streamReads struct{ n int }

func (r *streamReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "FROM activity_streams") {
		r.n++
	}
	return ctx
}

func (*streamReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A rule that uses a climb field sees the climbs without lifts. Any other rule
// does not read the recording.
func TestRulesSeeClimbsWithoutLifts(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	id := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2030, 1, 5, 9, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	exec(`UPDATE activities SET started_at = $2, ended_at = $3, elapsed_time_s = 600 WHERE id = $1`, id, start, end)
	points := make([]model.StreamPoint, 121)
	for i := range points {
		points[i] = model.StreamPoint{Time: start.Add(time.Duration(i) * 5 * time.Second), DistanceM: new(float64(i) * 15), AltitudeM: new(1000 + float64(i)*3)}
	}
	if err := db.InsertStreams(ctx, id, points); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO activity_climbs (activity_id, climb_number, start_distance_m, end_distance_m, length_m, elevation_gain_m, avg_gradient_pct, max_gradient_pct, category)
		VALUES ($1, 1, 0, 1800, 1800, 360, 20, 20, '2')`, id)
	exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed)
		VALUES ($1, $2, $3, 600, 360, 0, 1800, 'high', true)`, id, start, end)
	if err := db.RecomputeLiftStats(ctx, owner, id); err != nil {
		t.Fatal(err)
	}

	cfg := db.Pool.Config()
	reads := &streamReads{}
	cfg.ConnConfig.Tracer = reads
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	traced := &database.DB{Pool: pool}
	rule := func(name, conditions, actions string) model.AutomationRule {
		t.Helper()
		r, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
			Name: name, TriggerEvent: "on_manual_apply", Conditions: json.RawMessage(conditions), Actions: json.RawMessage(actions),
		})
		if err != nil {
			t.Fatal(err)
		}
		return *r
	}
	const private = `[{"action":"set_visibility","params":{"visibility":"private"}}]`
	cycling := rule("No climb field", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, private)
	noClimbs := rule("No climbs", `[{"field":"climb_count","op":"eq","value":0}]`, private)
	climbs := rule("Climbs", `[{"field":"climb_count","op":"gte","value":1}]`, private)
	title := rule("Title", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, `[{"action":"set_name","params":{"template":"Climbs: {climb_count}"}}]`)

	for _, tc := range []struct {
		rule          model.AutomationRule
		matches, read int
	}{{cycling, 1, 0}, {climbs, 0, 1}, {title, 1, 1}} {
		reads.n = 0
		got, err := PreviewRuleMatches(ctx, traced, nil, owner, tc.rule, []string{id})
		if err != nil || len(got) != tc.matches || min(reads.n, 1) != tc.read {
			t.Errorf("%s: preview = %d matches, %v, %d reads of the recording; want %d and %d", tc.rule.Name, len(got), err, reads.n, tc.matches, tc.read)
		}
	}
	// The preview of the app reads with a role that may not read the lifts.
	restricted := &database.DB{Pool: db.Pool}
	if err := restricted.OpenReadonly(ctx, testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restricted.ReadonlyPool.Close)
	for _, compare := range []bool{false, true} {
		result, err := SimulateSavedRules(ctx, restricted, owner, noClimbs.ID, compare, 0, 10)
		if err != nil {
			t.Errorf("simulation, comparison %t: %v", compare, err)
			continue
		}
		if got, _ := json.Marshal(result); !strings.Contains(string(got), id) {
			t.Errorf("simulation, comparison %t: %s, want the activity", compare, got)
		}
	}
	reads.n = 0
	if changed, err := ApplyRulesToActivity(ctx, traced, id, owner, []model.AutomationRule{climbs}, Manual); err != nil || changed {
		t.Errorf("climb rule applied: %v, %v", changed, err)
	}
	if _, err := ApplyRulesToActivity(ctx, db, id, owner, []model.AutomationRule{title}, Manual); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(title, '') FROM activities WHERE id = $1`, id).Scan(&name); err != nil || name != "Climbs: 0" {
		t.Errorf("title = %q, %v", name, err)
	}
}
