package main

import (
	"path/filepath"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// newTaskWorkerID returns the id of this server process in task_workers. It
// is created once per process start and used for both the stamped database
// pool and the engine.
func newTaskWorkerID() string { return uuid.NewString() }

// taskEngineConfig builds the engine configuration of the server process
// from the environment (SKADIA_TASK_WORKER, SKADIA_TASK_VOLUMES) and the
// configured data directories.
func taskEngineConfig(cfg *config.Config, workerID string, st tasks.SettingsSource) (tasks.Config, error) {
	runsTasks, err := tasks.ParseWorkerMode(cfg.TaskWorker)
	if err != nil {
		return tasks.Config{}, err
	}
	volumes, err := tasks.ParseVolumes(cfg.TaskVolumes)
	if err != nil {
		return tasks.Config{}, err
	}
	return tasks.Config{
		WorkerID:             workerID,
		RunsTasks:            runsTasks,
		Volumes:              volumes,
		VolumeDirs:           taskVolumeDirs(cfg),
		DatabaseURL:          cfg.DatabaseURL,
		Settings:             st,
		CapabilityConfigured: capabilityConfiguredFunc(cfg),
	}, nil
}

// taskVolumeDirs resolves the shared data volumes to the directories this
// process uses for them (disk checks and the disk guard).
func taskVolumeDirs(cfg *config.Config) map[string]string {
	dirs := map[string]string{}
	set := func(volume, dir string) {
		if dir != "" {
			dirs[volume] = dir
		}
	}
	set(tasks.VolumeOSM, cfg.OSMDataDir)
	set(tasks.VolumeDEM, cfg.DEMDataDir)
	set(tasks.VolumeBRouter, cfg.BRouterSegmentsDir)
	if cfg.RoutingGraphPath != "" {
		base := filepath.Dir(cfg.RoutingGraphPath)
		set(tasks.VolumeRouting, filepath.Join(base, "tiles"))
		set(tasks.VolumeCoverage, filepath.Join(base, "coverage"))
	}
	set(tasks.VolumeLibrary, cfg.LibraryBasePath)
	return dirs
}

// capabilityConfiguredFunc reports whether a build capability is configured
// on this worker. "Configured" depends only on the deployment profile and the
// storage settings, so it is computed once without runtime probes (which
// would block a claim transaction on network calls).
func capabilityConfiguredFunc(cfg *config.Config) func(string) bool {
	caps := capabilities.BuildFromRuntime(capabilities.DetectInput{
		DeploymentProfile:    cfg.DeploymentProfile,
		DeploymentProfileSrc: cfg.DeploymentProfileSource,
		StorageMode:          cfg.StorageMode,
		StorageBackend:       cfg.StorageBackend,
		ImportAllowedDirs:    cfg.ImportAllowedDirs,
	}, capabilities.RuntimeProbeState{})
	return func(key string) bool {
		state, ok := caps.Features[key]
		return ok && state.Configured
	}
}

// legacyResumeHooks forwards the reaper's resume hooks to the functions
// installed once the handler exists. The engine is built right after the
// migrations (its worker row must exist before any job row is written), the
// handler much later; the reaper calls the hooks only after Engine.Start,
// which runs after install.
type legacyResumeHooks struct {
	resumable func(tasks.LegacyJob) bool
	resume    func(tasks.LegacyJob)
}

func (l *legacyResumeHooks) hooks() tasks.Hooks {
	return tasks.Hooks{
		NotifySystemFailure: tasks.NotifyAdminsOfSystemFailure,
		Resumable: func(j tasks.LegacyJob) bool {
			return l.resumable != nil && l.resumable(j)
		},
		Resume: func(j tasks.LegacyJob) {
			if l.resume != nil {
				l.resume(j)
			}
		},
	}
}

// installLegacyResumeHooks connects the reaper's resume hooks to the
// handler. Until the handler provides its resume entry points, the hooks
// stay unset and the reaper ends orphaned legacy jobs as interrupted.
func installLegacyResumeHooks(l *legacyResumeHooks, h *handler.Handler) {}
