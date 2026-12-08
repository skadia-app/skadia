package main

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestTaskEngineConfig(t *testing.T) {
	cfg := &config.Config{
		DatabaseURL:        "postgres://example/db",
		OSMDataDir:         "/data/osm",
		DEMDataDir:         "/data/dem",
		BRouterSegmentsDir: "/data/brouter/segments",
		RoutingGraphPath:   "/data/routing/graph.bin",
		LibraryBasePath:    "/data/library",
		TaskWorker:         "none",
		TaskVolumes:        "osm,library",
		DeploymentProfile:  "full",
		StorageBackend:     "local",
		StorageMode:        "local",
	}
	tc, err := taskEngineConfig(cfg, "worker-1", nil)
	if err != nil {
		t.Fatalf("taskEngineConfig: %v", err)
	}
	if tc.WorkerID != "worker-1" || tc.RunsTasks || tc.DatabaseURL != cfg.DatabaseURL {
		t.Errorf("config = %+v", tc)
	}
	if !slices.Equal(tc.Volumes, []string{"osm", "library"}) {
		t.Errorf("volumes = %v", tc.Volumes)
	}
	wantDirs := map[string]string{
		"osm": "/data/osm", "dem": "/data/dem", "brouter": "/data/brouter/segments",
		"routing": "/data/routing/tiles", "coverage": "/data/routing/coverage", "library": "/data/library",
	}
	if len(tc.VolumeDirs) != len(wantDirs) {
		t.Errorf("volume dirs = %v", tc.VolumeDirs)
	}
	for v, dir := range wantDirs {
		if tc.VolumeDirs[v] != dir {
			t.Errorf("volume %s dir = %q, want %q", v, tc.VolumeDirs[v], dir)
		}
	}
	if !tc.CapabilityConfigured(capabilities.KeyOSMImport) {
		t.Error("osm_import not configured on a full profile")
	}
	if tc.CapabilityConfigured("no_such_capability") {
		t.Error("unknown capability reported configured")
	}

	cfg.DeploymentProfile = "core"
	core, err := taskEngineConfig(cfg, "worker-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if core.CapabilityConfigured(capabilities.KeyOSMImport) {
		t.Error("osm_import configured on the core profile")
	}

	for _, bad := range []struct{ worker, volumes string }{{"some", ""}, {"", "osm,tiles"}} {
		cfg.TaskWorker, cfg.TaskVolumes = bad.worker, bad.volumes
		if _, err := taskEngineConfig(cfg, "worker-1", nil); err == nil {
			t.Errorf("worker=%q volumes=%q accepted", bad.worker, bad.volumes)
		}
	}
}

func TestLegacyResumeHooksForwardAfterInstall(t *testing.T) {
	l := &legacyResumeHooks{}
	hooks := l.hooks()
	job := tasks.LegacyJob{ID: "j1", JobType: "segment_recompute"}
	if hooks.Resumable(job) {
		t.Fatal("resumable before install")
	}
	hooks.Resume(job) // no-op before install

	var resumed string
	l.resumable = func(j tasks.LegacyJob) bool { return j.JobType == "segment_recompute" }
	l.resume = func(j tasks.LegacyJob) { resumed = j.ID }
	if !hooks.Resumable(job) {
		t.Fatal("hook not forwarded")
	}
	hooks.Resume(job)
	if resumed != "j1" {
		t.Fatalf("resumed %q", resumed)
	}
	if hooks.NotifySystemFailure == nil {
		t.Fatal("no system failure notification hook")
	}
}
