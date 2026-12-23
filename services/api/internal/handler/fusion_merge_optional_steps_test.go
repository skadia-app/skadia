package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Two overlapping recordings with something to lose in every optional step.
type optionalStepsFixture struct {
	pool        *pgxpool.Pool
	h           *Handler
	user        string
	meta, other string
}

func newOptionalStepsFixture(t *testing.T) optionalStepsFixture {
	t.Helper()
	ctx := t.Context()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)
	f := optionalStepsFixture{pool, h, user, insertMinimalActivity(t, h.DB, user), insertMinimalActivity(t, h.DB, user)}

	base := time.Date(2025, 3, 4, 9, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, h.DB, base, f.meta, f.other)
	for id, tag := range map[string]string{f.meta: "alpha", f.other: "beta"} {
		insertStreams(t, h.DB, id, []model.StreamPoint{
			{Time: base, Lat: new(47.5), Lng: new(11.5), AltitudeM: new(700.0), HeartRate: new(int16(130)), PowerW: new(int16(200))},
			{Time: base.Add(time.Minute), Lat: new(47.501), Lng: new(11.5), AltitudeM: new(720.0), HeartRate: new(int16(140)), PowerW: new(int16(220))},
		})
		if _, err := pool.Exec(ctx, `
			WITH tag AS (
				INSERT INTO tags (user_id, name, color, activity_count) VALUES ($1, $2, '#ffffff', 0) RETURNING id
			)
			INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT $3, id, 'test' FROM tag`, user, tag, id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text], title = 'Ride ' || $2::text WHERE id = $1`, id, tag); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, confidence, rejected_by_user, source)
			VALUES ($1, $2::timestamptz, $2::timestamptz + interval '5 minutes', 300, 90, 'high', true, 'heuristic')`,
			id, base.Add(time.Duration(len(tag))*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET description = 'Primary recording' WHERE id = $1`, f.meta); err != nil {
		t.Fatal(err)
	}
	assignTestPrimaryGear(t, h, user, f.meta, insertTestGearForFusion(t, h, user, "Road Bike"))
	return f
}

func (f optionalStepsFixture) merge(ctx context.Context, tx *mockTx, change func(*FusionMergeRequest)) *httptest.ResponseRecorder {
	f.h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
		var err error
		tx.Tx, err = f.pool.Begin(ctx)
		return tx, err
	}
	body := FusionMergeRequest{Sources: []string{f.meta, f.other}, FieldMap: map[string]string{"hr": f.other, "gps": f.meta}}
	if change != nil {
		change(&body)
	}
	rr := httptest.NewRecorder()
	f.h.FusionMerge(rr, httptest.NewRequestWithContext(withUserAndAdmin(ctx, f.user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(body))))
	return rr
}

// An error aborts the whole PostgreSQL transaction unless a savepoint contains
// it. Every optional step must therefore survive a real one.
func TestFusionMerge_OptionalStepFailureCommitsWithWarning(t *testing.T) {
	selectOther := func(field func(*FusionMergeRequest) **string) func(optionalStepsFixture, *FusionMergeRequest) {
		return func(f optionalStepsFixture, r *FusionMergeRequest) { *field(r) = &f.other }
	}
	tagsSource := selectOther(func(r *FusionMergeRequest) **string { return &r.TagsSource })
	union := func(_ optionalStepsFixture, r *FusionMergeRequest) { r.TagsMerge = true }
	const (
		alpha = "alpha"
		beta  = "beta"
	)
	for _, tc := range []struct {
		name    string
		fails   string // part of the failing statement
		nth     int    // which of the matching statements fails, from 0
		change  func(optionalStepsFixture, *FusionMergeRequest)
		warning string
		tags    []string // names and links alike
	}{
		{"title", "set title = $2", 0, selectOther(func(r *FusionMergeRequest) **string { return &r.TitleSource }), "title copy failed", []string{alpha}},
		{"field_aggregates", "set avg_heart_rate = s.avg_heart_rate", 0, nil, `override for field "hr" failed`, []string{alpha}},
		{"session_fields", "coalesce(t.training_load_peak", 0, nil, "session fields", []string{alpha}},
		{"gear", "insert into activity_gear_assignments", 0, nil, "gear could not be copied", []string{alpha}},
		{"default_tags", "insert into activity_tags", 0, nil, "tags could not be copied", nil},
		{"selected_tag_names", "set tags = s.tags", 0, tagsSource, "tags could not be copied", nil},
		{"selected_tag_links", "insert into activity_tags", 0, tagsSource, "tags could not be copied", nil},
		{"union_first_links", "insert into activity_tags", 0, union, "tags merge failed for 1 source(s)", []string{beta}},
		{"union_last_links", "insert into activity_tags", 1, union, "tags merge failed for 1 source(s)", []string{alpha}},
		{"union_first_names", "set tags = coalesce", 0, union, "tags merge failed for 1 source(s)", []string{beta}},
		{"union_last_names", "set tags = coalesce", 1, union, "tags merge failed for 1 source(s)", []string{alpha}},
		{"stream_power", "select time, power_w, ", 0, nil, "aggregate recompute failed", []string{alpha}},
		{"stream_aggregates", "coalesce(sub.min_speed", 0, nil, "aggregate recompute failed", []string{alpha}},
		{"elevation", "with non_null as", 0, nil, "elevation could not be computed", []string{alpha}},
		{"rejected_lifts", "insert into activity_lift_candidates", 0, nil, "rejected lift", []string{alpha}},
		{"rejected_lift_count", "from activity_lift_candidates alc", 0, nil, "rejected lift", []string{alpha}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newOptionalStepsFixture(t)
			seen := 0
			tx := &mockTx{shouldFail: func(sql string) bool {
				if !strings.Contains(strings.ToLower(strings.Join(strings.Fields(sql), " ")), tc.fails) {
					return false
				}
				seen++
				return seen == tc.nth+1
			}}
			rr := f.merge(ctx, tx, func(r *FusionMergeRequest) {
				if tc.change != nil {
					tc.change(f, r)
				}
			})
			if !tx.tripped.Load() {
				t.Fatal("the failing statement was never sent")
			}
			if rr.Code != http.StatusCreated {
				t.Fatalf("merge: %d %s", rr.Code, rr.Body.String())
			}
			var response fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Warnings) != 1 || !strings.Contains(response.Warnings[0], tc.warning) {
				t.Errorf("warnings = %q, want one with %q", response.Warnings, tc.warning)
			}

			// The steps after the failed one are stored as well.
			var hidden, audits int
			var names, links []string
			if err := f.pool.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM activities WHERE parent_id = $1),
				(SELECT count(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'fusion_merge'),
				(SELECT COALESCE(array_agg(n ORDER BY n), '{}') FROM activities a, unnest(a.tags) n WHERE a.id = $1),
				(SELECT COALESCE(array_agg(t.name ORDER BY t.name), '{}') FROM activity_tags l JOIN tags t ON t.id = l.tag_id WHERE l.activity_id = $1)`,
				response.ID).Scan(&hidden, &audits, &names, &links); err != nil {
				t.Fatal(err)
			}
			if hidden != 2 || audits != 1 {
				t.Errorf("hidden sources = %d, audit entries = %d, want 2 and 1", hidden, audits)
			}
			if !slices.Equal(names, tc.tags) || !slices.Equal(links, tc.tags) {
				t.Errorf("tag names = %v, links = %v, want %v for both", names, links, tc.tags)
			}
			var stale int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM tags t WHERE t.user_id = $1
				AND t.activity_count <> (SELECT count(*) FROM activity_tags l WHERE l.tag_id = t.id)`, f.user).Scan(&stale); err != nil || stale != 0 {
				t.Errorf("tags with a wrong activity count = %d, err = %v", stale, err)
			}
		})
	}
}

func TestFusionMerge_RequiredStepFailureChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fails  []string
		cancel bool
	}{
		{"gps_flag", []string{"SET has_gps"}, false},
		// Names without links must not be stored.
		{"tag_names_cannot_be_reconciled", []string{"INSERT INTO activity_tags", "SET tags = COALESCE"}, false},
		{"canceled_in_optional_step", []string{"COALESCE(sub.min_speed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOptionalStepsFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			matches := sqlContains(tc.fails...)
			failures := 0
			tx := &mockTx{repeat: true, shouldFail: func(sql string) bool {
				if !matches(sql) {
					return false
				}
				failures++
				if tc.cancel {
					cancel()
				}
				return true
			}}
			if tc.cancel {
				tx.injectedErr = context.Canceled
			}
			rr := f.merge(ctx, tx, nil)
			if rr.Code != http.StatusInternalServerError || failures != len(tc.fails) {
				t.Fatalf("merge after %d failed statements: %d %s", failures, rr.Code, rr.Body.String())
			}
			tx.requireClosed(t)
			var activities, hidden int
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*), count(parent_id) FROM activities WHERE user_id = $1`,
				f.user).Scan(&activities, &hidden); err != nil || activities != 2 || hidden != 0 {
				t.Fatalf("activities = %d, hidden = %d, err = %v; want the two visible sources", activities, hidden, err)
			}
		})
	}
}
