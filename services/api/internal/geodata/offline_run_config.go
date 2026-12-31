package geodata

import (
	"context"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const (
	// OfflineGarbageGrace is how long a superseded archive stays in the
	// store, so readers that loaded the previous manifest can finish.
	OfflineGarbageGrace = 10 * time.Minute
	// offlineOrphanAge is the age from which a store object that no row
	// names is deleted (a crash between upload and commit).
	offlineOrphanAge = time.Hour
	// offlineProbeFileAge is the age from which a leftover write probe file
	// in the scratch directory is deleted.
	offlineProbeFileAge = time.Hour
	// offlineRetryDelay is the wait before an automatic run retries a cell
	// that failed with a code that retries after a day.
	offlineRetryDelay = 24 * time.Hour
	// offlineStartBytesPerSecond is the assumed upstream throughput until
	// one was measured.
	offlineStartBytesPerSecond = 5e6
	// offlineMinUnitLimit is the lower bound of a cell's time limit.
	offlineMinUnitLimit = time.Hour
	// offlineMeasureMinBytes is the smallest download that updates the
	// measured throughput.
	offlineMeasureMinBytes = 4 << 20
	// offlineFinishTimeout bounds the bookkeeping after the cells of a run
	// that was stopped.
	offlineFinishTimeout = time.Minute
	// offlineErrorMessageMax bounds the error text stored with a cell.
	offlineErrorMessageMax = 500
)

// OfflineSettings reads the settings of geodata.offline_map at each run.
type OfflineSettings struct {
	Source tasks.SettingsSource // nil: the registered defaults
}

func (s OfflineSettings) value(key string) string {
	if s.Source != nil {
		if v := s.Source.Get(key).Value; v != "" {
			return v
		}
	}
	return settings.KeysByKey[key].Default
}

// RefreshDays returns geodata.offline_refresh_days: the age of the oldest
// build of the cells of auto-update areas that starts a move.
func (s OfflineSettings) RefreshDays() int {
	n, err := settings.ParseGeodataOfflineRefreshDays(s.value(settings.GeodataOfflineRefreshDaysKey))
	if err != nil {
		n, _ = strconv.Atoi(settings.DefaultGeodataOfflineRefreshDays)
	}
	return n
}

// MoveBudgetBytes returns geodata.offline_move_budget_gb in bytes: the
// downloads of the budgeted units of one run (cause refresh and move work;
// the overview and the cells of an admin change or area update are built
// beyond it); 0 means no bound.
func (s OfflineSettings) MoveBudgetBytes() int64 {
	gb, err := settings.ParseGeodataOfflineMoveBudgetGB(s.value(settings.GeodataOfflineMoveBudgetGBKey))
	if err != nil {
		gb, _ = strconv.ParseInt(settings.DefaultGeodataOfflineMoveBudgetGB, 10, 64)
	}
	return gb << 30
}

// LimitsOff reports whether tasks.geodata_max_runtime_hours = 0 switches
// the time limits of the cells off.
func (s OfflineSettings) LimitsOff() bool {
	return tasks.GeodataMaxRuntime(s.Source) == tasks.NoLimit
}

// OfflineConfig wires an OfflineBuilder. DB, Store, ScratchDir and
// Upstream are required.
type OfflineConfig struct {
	DB DB
	// Jobs records the figures of a run in its job row; nil: DB.
	Jobs       Querier
	Store      offlinemap.Store
	ScratchDir string // OFFLINE_MAP_DIR/scratch (offlinemap.ScratchDir)
	// Upstream is the process's one client of the upstream build host; its
	// slots bound the concurrent requests of builds and plan estimates.
	Upstream *offlinemap.Upstream
	Settings OfflineSettings
	// Request requests a further run of geodata.offline_map; defaults to
	// tasks.RequestRun of its built-in schedule.
	Request func(ctx context.Context, mode tasks.RequestMode) error
	// Invalidate drops cached capabilities (capabilities.InvalidateCache)
	// after the overview was published or removed; nil does nothing.
	Invalidate func()
	// AfterRun is called at the end of every run that kept its job: the
	// first-run notification of area requests hangs here and checks every
	// request still due, whichever areas the run settled. nil does
	// nothing; an error is logged.
	AfterRun func(ctx context.Context, q Querier) error
	// Now defaults to time.Now (ages of store objects and scratch files).
	Now func() time.Time
	// WindowOpen defaults to tasks.WindowOpen.
	WindowOpen func() bool
	// CheckDisk defaults to tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// Sleep waits for the grace of superseded archives at the end of a run
	// (default: a timer honouring ctx).
	Sleep func(ctx context.Context, d time.Duration) error
}

// OfflineBuilder is the run of geodata.offline_map: it brings the published
// cells and overview of the offline map to the desired set of the offline
// areas.
type OfflineBuilder struct {
	cfg OfflineConfig
	// budgetBytes overrides the download budget of the settings when
	// positive (tests: archives of a few kilobytes).
	budgetBytes int64
	// measureMinBytes overrides offlineMeasureMinBytes when positive
	// (tests: archives of a few kilobytes).
	measureMinBytes int64
}

// NewOfflineBuilder returns a builder; missing hooks get their defaults.
func NewOfflineBuilder(cfg OfflineConfig) *OfflineBuilder {
	if cfg.Jobs == nil {
		cfg.Jobs = cfg.DB
	}
	if cfg.Request == nil {
		cfg.Request = func(ctx context.Context, mode tasks.RequestMode) error {
			_, err := tasks.RequestRun(ctx, OfflineMapKey, mode)
			return err
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.WindowOpen == nil {
		cfg.WindowOpen = tasks.WindowOpen
	}
	if cfg.CheckDisk == nil {
		cfg.CheckDisk = tasks.CheckDisk
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
	}
	return &OfflineBuilder{cfg: cfg}
}

// Upstream returns the builder's upstream client (shared with the plan's
// estimates).
func (b *OfflineBuilder) Upstream() *offlinemap.Upstream { return b.cfg.Upstream }
