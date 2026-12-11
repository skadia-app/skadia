package geodata

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// RefreshKey is the task key and built-in schedule key of geodata.refresh.
const RefreshKey = "geodata.refresh"

// RefreshParamRedownload is the param of geodata.refresh that says what a
// scheduled refresh does with a source too old to patch.
const RefreshParamRedownload = "redownload"

// Values of the redownload param.
const (
	RedownloadNever      = "never"        // ask: the area waits for "Neu laden"
	RedownloadWhenTooOld = "when_too_old" // download when the patch reports the source too old
	RedownloadAlways     = "always"       // load fresh files on every run
)

// RedownloadValues lists the values of the redownload param.
var RedownloadValues = []string{RedownloadNever, RedownloadWhenTooOld, RedownloadAlways}

// RefreshParams are the params of a geodata.refresh run.
type RefreshParams struct {
	Redownload string `json:"redownload,omitempty"`
}

// ParseRefreshParams parses and validates the params of geodata.refresh;
// empty params and a missing redownload mean "never".
func ParseRefreshParams(raw json.RawMessage) (RefreshParams, error) {
	var p RefreshParams
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return RefreshParams{}, fmt.Errorf("refresh params: %w", err)
		}
	}
	switch p.Redownload {
	case "":
		p.Redownload = RedownloadNever
	case RedownloadNever, RedownloadWhenTooOld, RedownloadAlways:
	default:
		return RefreshParams{}, fmt.Errorf("refresh params: unknown redownload value %q", p.Redownload)
	}
	return p, nil
}

// op returns the op a refresh with this setting adds to a flagged area.
func (p RefreshParams) op() (Op, bool) {
	switch p.Redownload {
	case RedownloadWhenTooOld:
		return OpRedownloadIfTooOld, true
	case RedownloadAlways:
		return OpRedownload, true
	}
	return "", false
}

// RefreshOptions describe one refresh run.
type RefreshOptions struct {
	Params RefreshParams
	// Admin is set for a run an admin requested: it passes over nothing for
	// freshness and sets the manual marker on the areas it flags.
	Admin bool
	// Period is the nominal period of the run's schedule (freshness).
	Period time.Duration
}

// freshnessSteps are the steps whose duration makes up "the last update" of
// an area.
var freshnessSteps = []StepID{StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich}

// areaFresh reports whether the area's data is fresh: the newer of its
// sources' fetched_at and patched_at (fetched_at alone with "always") is
// younger than the larger of half the period and twice the duration of the
// area's last update. An area with a source that has neither is not fresh.
func areaFresh(a Area, sources map[string]Source, p RefreshParams, period time.Duration, now time.Time) bool {
	threshold := period / 2
	var work float64
	last := LastRun(a.LastRunStats)
	for _, s := range freshnessSteps {
		work += last[string(s)].Seconds
	}
	threshold = max(threshold, time.Duration(2*work*float64(time.Second)))
	var oldest *time.Time
	for _, id := range a.SourceIDs {
		s, ok := sources[id]
		if !ok {
			return false
		}
		latest := s.FetchedAt
		if p.Redownload != RedownloadAlways && s.PatchedAt != nil && (latest == nil || s.PatchedAt.After(*latest)) {
			latest = s.PatchedAt
		}
		if latest == nil {
			return false
		}
		if oldest == nil || latest.Before(*oldest) {
			oldest = latest
		}
	}
	return oldest != nil && now.Sub(*oldest) < threshold
}

// RefreshAreas flags the areas a refresh serves (§ updates) and returns
// their ids. An area is flagged when it has auto_update, wants osm_data,
// was imported at least once, is neither being applied nor deleted, and —
// for a run no admin requested — its data is not fresh. A waiting flag
// keeps its time; the op of the redownload setting is added either way.
func RefreshAreas(ctx context.Context, db DB, opts RefreshOptions) ([]string, error) {
	areas, err := ListAreas(ctx, db)
	if err != nil {
		return nil, err
	}
	srcList, err := ListSources(ctx, db, nil)
	if err != nil {
		return nil, err
	}
	sources := make(map[string]Source, len(srcList))
	for _, s := range srcList {
		sources[s.ID] = s
	}
	now, err := reconcileNow(ctx, db)
	if err != nil {
		return nil, err
	}
	add := []string{}
	if op, ok := opts.Params.op(); ok {
		add = []string{string(op)}
	}
	var flagged []string
	for _, a := range areas {
		if !a.AutoUpdate || !a.HasFeature(FeatureOSMData) || a.OSMGeneration == 0 || a.HasOp(OpDelete) {
			continue
		}
		if !opts.Admin && areaFresh(a, sources, opts.Params, opts.Period, now) {
			slog.Info("geodata: refresh passes over a fresh area", "area", a.ID)
			continue
		}
		// The conditions are checked again on the locked row: an area that
		// a run started meanwhile is not flagged.
		tag, err := db.Exec(ctx, `
			UPDATE geo_areas a
			   SET refresh_requested_at = COALESCE(a.refresh_requested_at, now()),
			       requested_ops = ARRAY(SELECT o FROM unnest($2::text[]) WITH ORDINALITY AS t(o, n)
			                              WHERE o = ANY(a.requested_ops || $3::text[]) ORDER BY n),
			       manual_requested_at = CASE WHEN $4 THEN COALESCE(a.manual_requested_at, now())
			                                  ELSE a.manual_requested_at END,
			       updated_at = now()
			 WHERE a.id = $1 AND a.auto_update AND 'osm_data' = ANY(a.features) AND a.osm_generation > 0
			   AND NOT ('delete' = ANY(a.requested_ops))
			   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id = a.working_job_id AND j.status = 'running')`,
			a.ID, opStrings(AllOps), add, opts.Admin)
		if err != nil {
			return flagged, fmt.Errorf("flag area %s for a refresh: %w", a.ID, err)
		}
		if tag.RowsAffected() > 0 {
			flagged = append(flagged, a.ID)
		} else {
			slog.Info("geodata: refresh passes over an area that is being applied", "area", a.ID)
		}
	}
	return flagged, nil
}

// RefreshConfig wires a Refresher. DB is required.
type RefreshConfig struct {
	DB DB
	// RequestRun requests a run of geodata.reconcile; defaults to
	// tasks.RequestRun of its built-in schedule.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) error
}

// Refresher is the run of geodata.refresh.
type Refresher struct {
	cfg RefreshConfig
}

// NewRefresher returns a refresher; missing hooks get their defaults.
func NewRefresher(cfg RefreshConfig) *Refresher {
	if cfg.RequestRun == nil {
		cfg.RequestRun = requestReconcile
	}
	return &Refresher{cfg: cfg}
}

// Run flags the areas due for a refresh and requests a run of
// geodata.reconcile: in manual mode when an admin requested this run (the
// work then does not wait for the maintenance window), otherwise an
// automatic one, queued behind a running reconcile.
func (f *Refresher) Run(ctx context.Context, rc tasks.RunContext) error {
	params, err := ParseRefreshParams(rc.Params)
	if err != nil {
		return err
	}
	admin := rc.AdminRequested()
	flagged, err := RefreshAreas(ctx, f.cfg.DB, RefreshOptions{Params: params, Admin: admin, Period: rc.Period})
	if len(flagged) > 0 {
		slog.Info("geodata: areas flagged for a refresh", "areas", flagged, "redownload", params.Redownload, "admin", admin)
		mode := tasks.Automatic
		if admin {
			mode = tasks.Manual
		}
		// The request is made also when flagging stopped half-way: the
		// flagged areas must not wait for the next daily run.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if rerr := f.cfg.RequestRun(rctx, mode); rerr != nil {
			if err == nil {
				err = fmt.Errorf("request the reconcile run: %w", rerr)
			}
		}
	}
	if rep := rc.Reporter; rep != nil {
		rep.SetProgress(int64(len(flagged)))
	}
	return err
}
