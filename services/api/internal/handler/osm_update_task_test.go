package handler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type fakeRunContext struct {
	triggeredBy    string
	period         time.Duration
	continuesSince time.Time
	reporter       *nopUpdateReporter
	window         func() bool
	maxRuntime     time.Duration
	rerunRequests  int
	passOver       []string
}

func (c *fakeRunContext) TriggeredBy() string         { return c.triggeredBy }
func (c *fakeRunContext) Period() time.Duration       { return c.period }
func (c *fakeRunContext) ContinuesSince() time.Time   { return c.continuesSince }
func (c *fakeRunContext) Reporter() OSMUpdateReporter { return c.reporter }
func (c *fakeRunContext) WindowOpen() bool {
	if c.window == nil {
		return true
	}
	return c.window()
}
func (c *fakeRunContext) RequestRunAutomatic()             { c.rerunRequests++ }
func (c *fakeRunContext) GeodataMaxRuntime() time.Duration { return c.maxRuntime }
func (c *fakeRunContext) PassOverRegions(context.Context) []string {
	return c.passOver
}

func TestOSMRegionFresh(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	for _, tc := range []struct {
		name   string
		region osmUpdateRegion
		period time.Duration
		want   bool
	}{
		{"younger than half the period", osmUpdateRegion{LastUpdatedAt: ago(3 * 24 * time.Hour)}, week, true},
		{"older than half the period", osmUpdateRegion{LastUpdatedAt: ago(4 * 24 * time.Hour)}, week, false},
		{"imported_at when never updated", osmUpdateRegion{ImportedAt: now.Add(-time.Hour)}, week, true},
		{"twice the update duration wins", osmUpdateRegion{LastUpdatedAt: ago(5 * time.Hour), UpdateDurationS: intPtr(3 * 3600)}, 4 * time.Hour, true},
		{"import duration while no update duration", osmUpdateRegion{LastUpdatedAt: ago(5 * time.Hour), ImportDurationS: intPtr(3 * 3600)}, 0, true},
		{"update duration preferred over import duration", osmUpdateRegion{LastUpdatedAt: ago(5 * time.Hour), UpdateDurationS: intPtr(60), ImportDurationS: intPtr(3 * 3600)}, 0, false},
		{"no period, no durations", osmUpdateRegion{LastUpdatedAt: ago(time.Minute)}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := osmRegionFresh(tc.region, tc.period, now); got != tc.want {
				t.Fatalf("osmRegionFresh = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOSMUpdateUnitLimit(t *testing.T) {
	small := osmUpdateRegion{PBFSizeBytes: 100_000_000}   // 100 MB → 50 min
	large := osmUpdateRegion{PBFSizeBytes: 4_500_000_000} // 4.5 GB → 37.5 h
	if got := osmUpdateUnitLimit(24 * time.Hour)(small); got != 24*time.Hour {
		t.Fatalf("small region limit = %v, want 24h", got)
	}
	if got := osmUpdateUnitLimit(24 * time.Hour)(large); got != 37*time.Hour+30*time.Minute {
		t.Fatalf("large region limit = %v, want 37h30m", got)
	}
	if got := osmUpdateUnitLimit(OSMUpdateNoLimit)(large); got != OSMUpdateNoLimit {
		t.Fatalf("setting 0 limit = %v, want OSMUpdateNoLimit", got)
	}
}

func TestSelectOSMUpdateRegions(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	regions := []osmUpdateRegion{
		{RegionID: "fresh", LastUpdatedAt: at(time.Hour)},
		{RegionID: "stale", LastUpdatedAt: at(10 * 24 * time.Hour)},
		{RegionID: "done-by-stopped-run", LastUpdatedAt: at(30 * time.Minute)},
	}
	ids := func(rs []osmUpdateRegion) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			out = append(out, r.RegionID)
		}
		return out
	}

	scheduled := &fakeRunContext{triggeredBy: "schedule", period: 7 * 24 * time.Hour}
	if got := ids(selectOSMUpdateRegions(regions, scheduled, now, nil)); !slices.Equal(got, []string{"stale"}) {
		t.Fatalf("scheduled run selects %v, want [stale]", got)
	}

	manual := &fakeRunContext{triggeredBy: "manual", period: 7 * 24 * time.Hour}
	if got := ids(selectOSMUpdateRegions(regions, manual, now, nil)); len(got) != 3 {
		t.Fatalf("manual run selects %v, want all three", got)
	}

	continued := &fakeRunContext{triggeredBy: "manual", period: 7 * 24 * time.Hour, continuesSince: now.Add(-45 * time.Minute)}
	if got := ids(selectOSMUpdateRegions(regions, continued, now, nil)); !slices.Equal(got, []string{"fresh", "stale"}) {
		t.Fatalf("continued manual run selects %v, want [fresh stale]", got)
	}

	followUp := &fakeRunContext{triggeredBy: "task", period: 7 * 24 * time.Hour}
	if got := ids(selectOSMUpdateRegions(regions, followUp, now, []string{"stale"})); len(got) != 0 {
		t.Fatalf("follow-up run selects %v, want none (stale timed out before)", got)
	}
}

// A region that exceeds its time limit stops the run; the regions after it
// get an automatic follow-up run that passes over the timed-out region.
func TestRunOSMUpdateTimeoutRequestsFollowUpForRemainingRegions(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour)
	a := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-t1-"+suffix, []string{"summit"}, past)
	b := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-t2-"+suffix, []string{"summit"}, past)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	backend := &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(_ context.Context, id string) bool {
		if id == a.RegionID {
			cancel(tasks.ErrCauseTimeout) // the engine's limit of this unit
			return false
		}
		return true
	}}
	useFakeUpdateBackend(t, backend)

	rc := &fakeRunContext{triggeredBy: "schedule", period: 7 * 24 * time.Hour, reporter: &nopUpdateReporter{}, maxRuntime: 24 * time.Hour}
	if err := h.runOSMUpdate(ctx, rc, []osmUpdateRegion{a, b}, time.Now()); err == nil {
		t.Fatal("runOSMUpdate succeeded, want the stop error")
	}
	if _, ok := backend.imported[b.RegionID]; ok {
		t.Fatal("the run went on after the time limit")
	}
	if rc.rerunRequests != 1 {
		t.Fatalf("rerun requests = %d, want 1 for the remaining region", rc.rerunRequests)
	}
	params := rc.reporter.lastParams["admin.osm.update_all.failed"]
	if got, _ := params[osmUpdateTimedOutParam].([]string); !slices.Equal(got, []string{a.RegionID}) {
		t.Fatalf("run message params = %v, want %s = [%s]", params, osmUpdateTimedOutParam, a.RegionID)
	}

	// The follow-up passes over the timed-out region and keeps listing it.
	backend.imported = map[string][]string{}
	backend.onImport = nil
	followUp := &fakeRunContext{triggeredBy: "task", period: 7 * 24 * time.Hour, reporter: &nopUpdateReporter{}, maxRuntime: 24 * time.Hour,
		passOver: []string{a.RegionID}}
	if err := h.runOSMUpdate(context.Background(), followUp, []osmUpdateRegion{a, b}, time.Now()); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	if _, ok := backend.imported[a.RegionID]; ok || len(backend.imported) != 1 {
		t.Fatalf("follow-up imported %v, want only %s", backend.imported, b.RegionID)
	}
	if followUp.rerunRequests != 0 {
		t.Fatalf("follow-up requested %d further runs, want none", followUp.rerunRequests)
	}
	params = followUp.reporter.lastParams["admin.osm.update_all.completed"]
	if got, _ := params[osmUpdateTimedOutParam].([]string); !slices.Equal(got, []string{a.RegionID}) {
		t.Fatalf("follow-up message params = %v, want the inherited timed-out region", params)
	}
}

// PassOverRegions reads the timed-out regions of the latest ended run, and
// only for a run the job requested itself.
func TestOSMUpdateRunContextPassOverRegions(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	ctx := context.Background()
	marker := "test-pass-over-" + uuid.NewString()[:8]
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE entity_name = $1`, marker)
	})
	insert := func(status string, startedIn time.Duration, params string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO background_jobs (user_id, job_type, status, task_key, entity_name, started_at, metadata)
			VALUES ('system', $1, $2, $1, $3, now() + $4::interval, jsonb_build_object('params', $5::jsonb))
			RETURNING id::text`, osmUpdateScheduleKey, status, marker, startedIn.String(), params).Scan(&id); err != nil {
			t.Fatalf("insert run: %v", err)
		}
		return id
	}
	// Far in the future so that no other run of the test database is later.
	insert("failed", 1000*time.Hour, `{"timed_out_regions":["old"]}`)
	insert("failed", 1001*time.Hour, `{"timed_out_regions":["region-a","region-b"]}`)
	current := insert("running", 1002*time.Hour, `{}`)

	followUp := osmUpdateRunContext{rc: tasks.RunContext{JobID: current, TriggeredBy: tasks.TriggerTask}, h: h}
	if got := followUp.PassOverRegions(ctx); !slices.Equal(got, []string{"region-a", "region-b"}) {
		t.Fatalf("follow-up passes over %v, want [region-a region-b]", got)
	}
	scheduled := osmUpdateRunContext{rc: tasks.RunContext{JobID: current, TriggeredBy: tasks.TriggerSchedule}, h: h}
	if got := scheduled.PassOverRegions(ctx); got != nil {
		t.Fatalf("scheduled run passes over %v, want none", got)
	}
}

func TestRunOSMUpdateWindowLeavesRegionsAndRequestsRerun(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour)
	a := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-w1-"+suffix, []string{"summit"}, past)
	b := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-w2-"+suffix, []string{"summit"}, past)
	backend := &fakeUpdateBackend{imported: map[string][]string{}}
	useFakeUpdateBackend(t, backend)

	// The window closes after the first region.
	checks := 0
	rc := &fakeRunContext{triggeredBy: "schedule", period: 7 * 24 * time.Hour, reporter: &nopUpdateReporter{}, maxRuntime: 24 * time.Hour,
		window: func() bool { checks++; return checks == 1 }}
	if err := h.runOSMUpdate(context.Background(), rc, []osmUpdateRegion{a, b}, time.Now()); err != nil {
		t.Fatalf("runOSMUpdate: %v", err)
	}
	if _, ok := backend.imported[b.RegionID]; ok || len(backend.imported) != 1 {
		t.Fatalf("imported = %v, want only the first region", backend.imported)
	}
	if rc.rerunRequests != 1 {
		t.Fatalf("rerun requests = %d, want 1", rc.rerunRequests)
	}
	if len(rc.reporter.limits) != 1 || rc.reporter.limits[0] != 24*time.Hour {
		t.Fatalf("unit limits = %v, want [24h]", rc.reporter.limits)
	}

	// A run an admin requested ignores the window.
	backend.imported = map[string][]string{}
	manual := &fakeRunContext{triggeredBy: "manual", reporter: &nopUpdateReporter{}, window: func() bool { return false }}
	if err := h.runOSMUpdate(context.Background(), manual, []osmUpdateRegion{a, b}, time.Now()); err != nil {
		t.Fatalf("manual runOSMUpdate: %v", err)
	}
	if len(backend.imported) != 2 || manual.rerunRequests != 0 {
		t.Fatalf("manual run imported %v with %d rerun requests, want both regions and none", backend.imported, manual.rerunRequests)
	}
}

func TestRunOSMUpdateReportsFailedRegionAndContinues(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour)
	a := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-f1-"+suffix, []string{"summit"}, past)
	b := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-f2-"+suffix, []string{"summit"}, past)
	backend := &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(_ context.Context, id string) bool { return id != a.RegionID }}
	useFakeUpdateBackend(t, backend)

	rc := &fakeRunContext{triggeredBy: "manual", reporter: &nopUpdateReporter{}}
	err := h.runOSMUpdate(context.Background(), rc, []osmUpdateRegion{a, b}, time.Now())
	if err == nil || !strings.Contains(err.Error(), a.RegionID) {
		t.Fatalf("runOSMUpdate error = %v, want failure naming %s", err, a.RegionID)
	}
	if len(backend.imported) != 2 {
		t.Fatalf("imported = %v, want the run to continue after the failed region", backend.imported)
	}
	if !slices.Contains(rc.reporter.messages, "admin.osm.update_all.failed") {
		t.Fatalf("messages = %v", rc.reporter.messages)
	}
}

// A region stopped by an orderly shutdown is not a failed region: the run
// carries no failure message, so its history shows the shutdown cause.
func TestRunOSMUpdateShutdownIsNoRegionFailure(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour)
	a := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-s1-"+suffix, []string{"summit"}, past)
	b := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-s2-"+suffix, []string{"summit"}, past)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	backend := &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(_ context.Context, id string) bool {
		if id == a.RegionID {
			cancel(tasks.ErrCauseShutdown)
			return false
		}
		return true
	}}
	useFakeUpdateBackend(t, backend)

	rc := &fakeRunContext{triggeredBy: "manual", reporter: &nopUpdateReporter{}}
	if err := h.runOSMUpdate(ctx, rc, []osmUpdateRegion{a, b}, time.Now()); err == nil {
		t.Fatal("runOSMUpdate succeeded, want the stop error")
	}
	if slices.Contains(rc.reporter.messages, "admin.osm.update_all.failed") {
		t.Fatalf("messages = %v, want no failure message for a shutdown", rc.reporter.messages)
	}
	if rc.rerunRequests != 0 {
		t.Fatalf("rerun requests = %d, want none (the engine resumes a shutdown run)", rc.rerunRequests)
	}
}
