package handler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type fakeRunContext struct {
	triggeredBy    string
	period         time.Duration
	continuesSince time.Time
	reporter       *nopUpdateReporter
	window         func() bool
	maxRuntime     time.Duration
	rerunRequests  int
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
	if got := ids(selectOSMUpdateRegions(regions, scheduled, now)); !slices.Equal(got, []string{"stale"}) {
		t.Fatalf("scheduled run selects %v, want [stale]", got)
	}

	manual := &fakeRunContext{triggeredBy: "manual", period: 7 * 24 * time.Hour}
	if got := ids(selectOSMUpdateRegions(regions, manual, now)); len(got) != 3 {
		t.Fatalf("manual run selects %v, want all three", got)
	}

	continued := &fakeRunContext{triggeredBy: "manual", period: 7 * 24 * time.Hour, continuesSince: now.Add(-45 * time.Minute)}
	if got := ids(selectOSMUpdateRegions(regions, continued, now)); !slices.Equal(got, []string{"fresh", "stale"}) {
		t.Fatalf("continued manual run selects %v, want [fresh stale]", got)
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
