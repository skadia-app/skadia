package geodata

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// omPlan previews changes on the harness with the offline map env off.
func (h *omHarness) plan(off OfflinePlanEnv, changes ...PlanChange) (Plan, tasks.DiskNeed) {
	h.t.Helper()
	var seen tasks.DiskNeed
	env := PlanEnv{
		DB: h.tx, Volumes: Volumes{Dirs: Dirs{OfflineMap: h.dir}, Probe: fakeProbe(5 << 30)},
		CheckDisk: func(_ context.Context, n tasks.DiskNeed) tasks.DiskCheck {
			seen = n
			return tasks.DiskCheck{OK: true}
		},
		Now:     func() time.Time { return time.Now() },
		Offline: off,
	}
	p, err := BuildPlan(h.ctx, env, changes)
	if err != nil {
		h.t.Fatalf("plan: %v", err)
	}
	return p, seen
}

// offlineOf returns the offline part of area id in p.
func offlineOf(t *testing.T, p Plan, id string) *OfflinePlan {
	t.Helper()
	for _, ap := range p.Areas {
		if ap.ID == id {
			return ap.Offline
		}
	}
	t.Fatalf("no plan of %s in %+v", id, p.Areas)
	return nil
}

// warningOf returns the warning code of p for area id, if any.
func warningOf(p Plan, code, id string) (PlanWarning, bool) {
	for _, w := range p.Warnings {
		if w.Code == code && w.Params["area"] == id {
			return w, true
		}
	}
	return PlanWarning{}, false
}

func offlineNeed(n tasks.DiskNeed) (tasks.VolumeNeed, bool) {
	for _, v := range n.Volumes {
		if v.Volume == tasks.VolumeOfflineMap {
			return v, true
		}
	}
	return tasks.VolumeNeed{}, false
}

func detailInput(z int) *PlanAreaInput { return &PlanAreaInput{OfflineDetail: &z} }

func TestPlanDB_OfflineMap(t *testing.T) {
	h := newOmHarness(t)
	local := OfflinePlanEnv{Upstream: h.up, Store: offlinemap.StoreKindLocal}

	// A map-only add before anything is built: the cell and the overview
	// come from the Monday build; no step of the area run.
	legacyAt := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	withLegacy := local
	withLegacy.Legacy = func(context.Context) (offlinemap.LegacyInfo, bool) {
		return offlinemap.LegacyInfo{Path: "/tiles/basemap.pmtiles", Size: 99, ModTime: legacyAt}, true
	}
	withLegacy.Gate = func(context.Context) (*OfflineGate, error) {
		return &OfflineGate{Unavailable: OfflineStoreUnwritable}, nil
	}
	ten := 10
	p, need := h.plan(withLegacy, PlanChange{Op: ChangeAdd, Area: &PlanAreaInput{
		RegionID: "liechtenstein", Features: []string{"offline_map"}, OfflineDetail: &ten}})
	ap := p.Areas[0]
	if len(ap.Steps) != 0 {
		t.Fatalf("map-only add has steps %+v", ap.Steps)
	}
	op := ap.Offline
	if op == nil || op.MaxZoom != 10 || op.Cells != 1 || op.LocalCells != 0 || op.DownloadBytes <= 0 ||
		op.Build != h.monday || op.Basis != BasisMeasured || op.Bytes <= 0 || op.Seconds <= 0 {
		t.Fatalf("add = %+v", op)
	}
	if len(op.ByZoom) != 6 || op.ByZoom[10] != op.Bytes || op.ByZoom[15] < op.ByZoom[10] {
		t.Fatalf("by zoom = %v, bytes %d", op.ByZoom, op.Bytes)
	}
	if op.OverviewDownloadBytes <= 0 || op.OverviewDownloadBytes >= op.DownloadBytes {
		t.Fatalf("expected download to include both overview and area: %+v", op)
	}
	if p.Totals.DownloadBytes != op.DownloadBytes {
		t.Fatalf("totals download = %d, want %d", p.Totals.DownloadBytes, op.DownloadBytes)
	}
	if v, ok := offlineNeed(need); !ok || v.Persistent <= 0 || v.Transient <= 0 || !v.Measured {
		t.Fatalf("offline need = %+v (%v)", v, ok)
	}
	if !slices.ContainsFunc(p.Totals.FileSystems, func(fs PlanFileSystem) bool {
		return slices.Contains(fs.Volumes, tasks.VolumeOfflineMap) && fs.NeedBytes > 0
	}) {
		t.Fatalf("file systems = %+v", p.Totals.FileSystems)
	}
	if w, ok := warningOf(p, WarnOfflineLegacyArchive, "liechtenstein"); !ok || w.Params["path"] != "/tiles/basemap.pmtiles" ||
		w.Params["bytes"] != int64(99) {
		t.Fatalf("legacy warning = %+v (%v); warnings %+v", w, ok, p.Warnings)
	}
	if w, ok := warningOf(p, WarnOfflineUnavailable, "liechtenstein"); !ok || w.Params["reason"] != OfflineStoreUnwritable {
		t.Fatalf("unavailable warning = %+v (%v)", w, ok)
	}
	// A bucket store needs only the scratch copy on the volume.
	s3 := local
	s3.Store = offlinemap.StoreKindS3
	_, need = h.plan(s3, PlanChange{Op: ChangeAdd, Area: &PlanAreaInput{
		RegionID: "liechtenstein", Features: []string{"offline_map"}, OfflineDetail: &ten}})
	if v, _ := offlineNeed(need); v.Persistent != 0 || v.Transient <= 0 {
		t.Fatalf("s3 need = %+v", v)
	}

	// Build pa (cell W) and pb (cell E) from the Monday build.
	h.area("pa", omA, 10, true)
	h.area("pb", omEast, 10, true)
	h.mustRun(true)
	if r := h.row(cellW.String()); r == nil || r.Key == nil || *r.Build != h.monday {
		t.Fatalf("cell W = %+v", r)
	}

	// A lower detail is cut from the cell's own archive: no download.
	p, need = h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(9)})
	op = offlineOf(t, p, "pa")
	if op == nil || op.Cells != 1 || op.LocalCells != 1 || op.DownloadBytes != 0 || op.Build != h.monday ||
		op.Bytes <= 0 || op.Bytes > op.ByZoom[10] {
		t.Fatalf("lower detail = %+v", op)
	}
	if _, ok := offlineNeed(need); ok {
		t.Fatalf("lower detail needs space: %+v", need)
	}
	if len(p.Areas[0].Steps) != 0 {
		t.Fatalf("detail change has steps %+v", p.Areas[0].Steps)
	}
	// The area figures come from the cache: the second preview reads no
	// directory.
	gets, _, _ := h.host.counts()
	again, _ := h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(9)})
	if g, _, _ := h.host.counts(); g != gets {
		t.Fatalf("cached preview read the build: %d gets, before %d", g, gets)
	}
	if o := offlineOf(t, again, "pa"); o.Bytes != op.Bytes || o.LocalCells != 1 {
		t.Fatalf("cached preview = %+v, first %+v", o, op)
	}

	// A higher detail downloads the cell again.
	p, need = h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(12)})
	op = offlineOf(t, p, "pa")
	if op.Cells != 1 || op.LocalCells != 0 || op.DownloadBytes <= 0 || op.Build != h.monday {
		t.Fatalf("higher detail = %+v", op)
	}
	if _, ok := offlineNeed(need); !ok {
		t.Fatal("higher detail without offline need")
	}
	if _, ok := warningOf(p, WarnOfflineSeams, "pa"); ok {
		t.Fatalf("seams on the target build: %+v", p.Warnings)
	}

	// "Aktualisieren" of a map-only area takes the newest build: seams
	// with pb's cell next to it.
	p, _ = h.plan(local, PlanChange{Op: ChangeRefresh, ID: "pa"})
	op = offlineOf(t, p, "pa")
	if op.Build != h.latest || op.Cells != 1 || op.DownloadBytes <= 0 || len(p.Areas[0].Steps) != 0 {
		t.Fatalf("refresh = %+v, steps %+v", op, p.Areas[0].Steps)
	}
	w, ok := warningOf(p, WarnOfflineSeams, "pa")
	if !ok || w.Params["build_date"] != h.latest || !slices.Equal(w.Params["neighbour_dates"].([]string), []string{h.monday}) {
		t.Fatalf("seams = %+v (%v)", w, ok)
	}

	// Removing pa removes its cell: local, no upstream read.
	_, heads0, _ := h.host.counts()
	gets, _, _ = h.host.counts()
	p, _ = h.plan(local, PlanChange{Op: ChangeRemove, ID: "pa"})
	op = offlineOf(t, p, "pa")
	if op == nil || op.Cells != 1 || op.LocalCells != 1 || op.DownloadBytes != 0 || op.Build != "" || op.MaxZoom != 0 {
		t.Fatalf("remove = %+v", op)
	}
	if g, hd, _ := h.host.counts(); g != gets || hd != heads0 {
		t.Fatalf("removal read the upstream: %d/%d gets, %d/%d heads", g, gets, hd, heads0)
	}

	// Changes without offline work have no offline part.
	p, _ = h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(10)})
	if o := offlineOf(t, p, "pa"); o != nil {
		t.Fatalf("unchanged detail = %+v", o)
	}

	// No upstream in this process; an upstream that fails; a build of
	// another schema major.
	p, _ = h.plan(OfflinePlanEnv{}, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(13)})
	if w, ok := warningOf(p, WarnOfflineUpstreamUnavailable, "pa"); !ok || w.Params["reason"] != OfflineUpstreamNotConfigured {
		t.Fatalf("not configured = %+v", p.Warnings)
	}
	if op = offlineOf(t, p, "pa"); op.Cells != 1 || op.DownloadBytes != 0 || op.Build != "" {
		t.Fatalf("not configured = %+v", op)
	}
	h.host.set(h.monday, synthOfflineArchive(t, []offlinemap.CellID{cellW, cellE}, 10, "5.0.0"))
	p, _ = h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(13)})
	if w, ok := warningOf(p, WarnOfflineSchemaMismatch, "pa"); !ok || w.Params["schema"] != "5.0.0" ||
		w.Params["supported_major"] != offlinemap.SchemaMajor {
		t.Fatalf("schema = %+v", p.Warnings)
	}
	h.host.setStatus(http.StatusServiceUnavailable)
	p, _ = h.plan(local, PlanChange{Op: ChangeUpdate, ID: "pa", Area: detailInput(13)})
	if w, ok := warningOf(p, WarnOfflineUpstreamUnavailable, "pa"); !ok || w.Params["reason"] != OfflineUpstreamUnreachable {
		t.Fatalf("unreachable = %+v", p.Warnings)
	}
	h.host.setStatus(0)
}

func TestPlanDB_OfflineMapSharedCellsCountOnce(t *testing.T) {
	h := newOmHarness(t)
	local := OfflinePlanEnv{Upstream: h.up, Store: offlinemap.StoreKindLocal}
	h.area("sa", omA, 10, true)
	h.area("sb", omB, 10, true)
	h.mustRun(true)
	// Both areas raise their detail: cell W is counted for the first.
	p, _ := h.plan(local, PlanChange{Op: ChangeUpdate, ID: "sa", Area: detailInput(11)},
		PlanChange{Op: ChangeUpdate, ID: "sb", Area: detailInput(11)})
	a, b := offlineOf(t, p, "sa"), offlineOf(t, p, "sb")
	if a.Cells != 1 || a.DownloadBytes <= 0 || b.Cells != 0 || b.DownloadBytes != 0 || b.Bytes <= 0 {
		t.Fatalf("shared cell: sa %+v, sb %+v", a, b)
	}
	if p.Totals.DownloadBytes != a.DownloadBytes {
		t.Fatalf("totals = %d", p.Totals.DownloadBytes)
	}
	// Removing one of them shrinks the shared cell locally.
	p, _ = h.plan(local, PlanChange{Op: ChangeRemove, ID: "sb"})
	if o := offlineOf(t, p, "sb"); o.Cells != 1 || o.LocalCells != 1 || o.DownloadBytes != 0 {
		t.Fatalf("removal of a shared area = %+v", o)
	}
}

// Seams are looked for across the antimeridian: x = 0 and x = 63 are
// neighbours, the poles have none beyond them.
func TestOfflinePlanner_NeighbourBuildsWrapAtTheAntimeridian(t *testing.T) {
	last := uint32(offlinemap.CellsPerAxis - 1)
	east := offlinemap.CellID{X: last, Y: 20}
	west := offlinemap.CellID{X: 0, Y: 20}
	top := offlinemap.CellID{X: 0, Y: 0}
	old := "20261130"
	key := func(c offlinemap.CellID) *string { k := "cells/" + c.String(); return &k }
	p := &offlinePlanner{
		desired: OfflineDesired{Cells: map[offlinemap.CellID]offlinemap.CellSpec{
			east: {Cell: east}, west: {Cell: west}, top: {Cell: top},
		}},
		view: offlineViewData{rows: map[string]*offlineCellRow{
			west.String(): {Cell: west.String(), Key: key(west), Build: &old},
		}},
	}
	if got := p.neighbourBuilds([]offlinemap.CellSpec{{Cell: east}}, "20261207"); !slices.Equal(got, []string{old}) {
		t.Fatalf("seams of x = %d = %v, want the build of x = 0", last, got)
	}
	if got := p.neighbourBuilds([]offlinemap.CellSpec{{Cell: top}}, "20261207"); len(got) != 0 {
		t.Fatalf("seams of the top row = %v", got)
	}
}

// The plan's upstream reads take the process's upstream slots, shared with
// the builds: while another reader holds the only slot, the plan sends no
// request and waits for it.
func TestPlanDB_OfflineMapWaitsForAnUpstreamSlot(t *testing.T) {
	h := newOmHarness(t)
	monday, err := time.Parse("20060102", h.monday)
	if err != nil {
		t.Fatal(err)
	}
	up, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{
		BaseURL: h.host.srv.URL, Client: h.host.srv.Client(), Slots: 1,
		Now:         func() time.Time { return monday.AddDate(0, 0, 2).Add(12 * time.Hour) },
		Sleep:       func(context.Context, time.Duration) error { return nil },
		BackoffBase: time.Millisecond, BackoffMax: time.Millisecond, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	// Released at the latest when the test ends, before the host closes.
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var once sync.Once
	h.host.mu.Lock()
	h.host.onGet = func(string) {
		first := false
		once.Do(func() { first = true })
		if first {
			close(held)
			<-release
		}
	}
	h.host.mu.Unlock()
	holder := make(chan struct{})
	go func() {
		defer close(holder)
		_, _ = up.Open(context.Background(), h.latest)
	}()
	<-held
	gets, heads, _ := h.host.counts()

	ten := 10
	env := PlanEnv{
		DB: h.tx, Volumes: Volumes{Dirs: Dirs{OfflineMap: h.dir}, Probe: fakeProbe(5 << 30)},
		CheckDisk: func(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} },
		Now:       time.Now,
		Offline:   OfflinePlanEnv{Upstream: up, Store: offlinemap.StoreKindLocal},
	}
	type result struct {
		p   Plan
		err error
	}
	done := make(chan result, 1)
	go func() {
		p, err := BuildPlan(h.ctx, env, []PlanChange{{Op: ChangeAdd, Area: &PlanAreaInput{
			RegionID: "liechtenstein", Features: []string{"offline_map"}, OfflineDetail: &ten}}})
		done <- result{p, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("plan finished while the only slot was held: %+v %v", r.p.Warnings, r.err)
	case <-time.After(300 * time.Millisecond):
	}
	if g, hd, _ := h.host.counts(); g != gets || hd != heads {
		t.Fatalf("plan sent %d GETs and %d HEADs while the slot was held", g-gets, hd-heads)
	}

	free()
	<-holder
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if op := offlineOf(t, r.p, "liechtenstein"); op == nil || op.DownloadBytes <= 0 || len(r.p.Warnings) != 0 {
		t.Fatalf("plan after the slot was free = %+v, warnings %+v", op, r.p.Warnings)
	}
}
