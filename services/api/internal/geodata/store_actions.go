package geodata

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// ActionOptions are the options of an action on an area.
type ActionOptions struct {
	// IgnoreDisk is the request's ignore_disk_check: stored as
	// manual_ignore_disk when the action sets the manual marker.
	IgnoreDisk bool
	// BuildsSegments is the server's segment mode (Policy.BuildsSegments):
	// in build mode the rebuild also has work for an area with BRouter
	// routing only.
	BuildsSegments bool
	// Automatic marks an action no admin waits for (a planned change): it
	// never sets the manual marker, so its work waits for the maintenance
	// window and the disk rules like any automatic work. A marker an admin
	// set before stays.
	Automatic bool
	// CreatedAt, when set, binds the action to the area created at this
	// instant: an area stored under the same id but created at another time
	// (deleted and added again) counts as missing (ErrNotFound).
	CreatedAt *time.Time
	// Offline is the state an area that gains offline_map is checked against
	// (checkOfflineGain: CodeOfflineUnavailable,
	// CodeOfflineLegacyConfirmRequired). nil skips both checks: callers that
	// cannot tell (adoption, tests). The API and planned changes pass it.
	Offline *OfflineGate
	// Effect, when set, receives the work the action left for the tasks
	// (ActionEffect). It is written only when the action succeeds; a caller
	// that runs the action inside its own transaction requests the runs
	// after that transaction committed.
	Effect *ActionEffect
}

// actionResult is the change an admin action makes to a locked area.
type actionResult struct {
	bump       bool // desired_rev + 1
	addOps     []Op
	removeOps  []Op
	refresh    bool // refresh_requested_at = now()
	clearError bool // last_error = NULL, next_attempt_at = NULL
	// work marks an action that asks for work (everything except label and
	// auto_update): only such an action sets the manual marker, and only
	// when work is pending afterwards.
	work bool
	// offline marks a change that gives geodata.offline_map work
	// (ActionEffect.Offline); offlineRefresh sets
	// offline_refresh_requested_at = now().
	offline, offlineRefresh bool
}

// applyAction locks the area, lets fn decide the change, writes it and
// returns the area as stored.
func applyAction(ctx context.Context, db DB, id string, opts ActionOptions,
	fn func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error)) (Area, error) {
	var (
		out    Area
		effect ActionEffect
	)
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		a, err := GetAreaForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if opts.CreatedAt != nil && !a.CreatedAt.Equal(*opts.CreatedAt) {
			return ErrNotFound
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		res, err := fn(ctx, tx, &a)
		if err != nil {
			return err
		}
		if res.bump {
			a.DesiredRev++
		}
		ops := slices.Clone(a.RequestedOps)
		ops = append(ops, res.addOps...)
		ops = slices.DeleteFunc(ops, func(op Op) bool { return slices.Contains(res.removeOps, op) })
		a.RequestedOps = SortOps(ops)
		if res.refresh {
			a.RefreshRequestedAt = &now
		}
		if res.offlineRefresh {
			a.OfflineRefreshRequestedAt = &now
		}
		if res.clearError {
			a.LastError = nil
			a.NextAttemptAt = nil
		}
		if res.work && a.Pending() && !opts.Automatic {
			a.ManualRequestedAt = &now
			a.ManualIgnoreDisk = opts.IgnoreDisk
		}
		var lastErr []byte
		if a.LastError != nil {
			if lastErr, err = json.Marshal(a.LastError); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE geo_areas
			   SET label = $2, features = $3, categories = $4, auto_update = $5, desired_rev = $6,
			       refresh_requested_at = $7, requested_ops = $8, manual_requested_at = $9,
			       manual_ignore_disk = $10, last_error = $11, next_attempt_at = $12, offline_max_zoom = $13,
			       offline_refresh_requested_at = $14, updated_at = now()
			 WHERE id = $1`,
			a.ID, a.Label, FeatureStrings(SortFeatures(a.Features)), a.Categories, a.AutoUpdate, a.DesiredRev,
			a.RefreshRequestedAt, opStrings(a.RequestedOps), a.ManualRequestedAt, a.ManualIgnoreDisk,
			lastErr, a.NextAttemptAt, a.OfflineMaxZoom, a.OfflineRefreshRequestedAt); err != nil {
			return fmt.Errorf("update area %s: %w", a.ID, err)
		}
		if res.bump {
			// A change of features can make cells desired again: their
			// cleanup requests are taken back.
			if _, err := ClearDesiredCleanupRequests(ctx, tx); err != nil {
				return err
			}
		}
		out, err = GetArea(ctx, tx, id)
		if err == nil {
			effect = ActionEffect{Reconcile: res.work && out.Pending(), Offline: res.offline}
		}
		return err
	})
	if err == nil && opts.Effect != nil {
		*opts.Effect = effect
	}
	return out, err
}

// notDeleting refuses actions on an area that waits for its removal.
func notDeleting(a *Area) error {
	if a.HasOp(OpDelete) {
		return ErrAreaDeleting
	}
	return nil
}

// reRequested reports whether an admin request asks again for work that the
// running attempt has already captured: the op, or (refresh) the refresh.
// The run serves it, and its successful end would drop the request with
// the captured one, so such a request is refused with ErrAreaWorking.
func reRequested(running *Attempt, op Op, refresh bool) bool {
	if running == nil {
		return false
	}
	if refresh {
		return running.RefreshAt != nil
	}
	return slices.Contains(running.Ops, op)
}

// removeOSMNeeded reports whether taking osm_data away from an area has
// anything to delete: map data imported (or an import running), or a source
// file on disk that no other area lists.
func removeOSMNeeded(a Area, working, ownSourcePresent bool) bool {
	return a.OSMGeneration > 0 || working || ownSourcePresent
}

// refuseReRequest returns ErrAreaWorking when a run applying the area has
// captured op (or, with refresh, a refresh) already (reRequested).
func refuseReRequest(ctx context.Context, q Querier, a *Area, op Op, refresh bool) error {
	if a.WorkingJobID == nil {
		return nil
	}
	running, err := runningAttempt(ctx, q, *a)
	if err != nil {
		return err
	}
	if reRequested(running, op, refresh) {
		return ErrAreaWorking
	}
	return nil
}

// runningAttempt returns the attempt of the run applying the area, nil when
// no running job applies it.
func runningAttempt(ctx context.Context, q Querier, a Area) (*Attempt, error) {
	working, err := AreaWorking(ctx, q, a)
	if err != nil || !working {
		return nil, err
	}
	at := a.Attempt
	return &at, nil
}

// ownSourcePresent reports whether one of the area's sources is on disk and
// listed by no other area with osm_data (the source removal would delete its
// file). Areas without osm_data (a map-only area, for example) list sources
// but never use their files.
func ownSourcePresent(ctx context.Context, q Querier, a Area) (bool, error) {
	if len(a.SourceIDs) == 0 {
		return false, nil
	}
	var ok bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1 FROM geo_sources s
		     WHERE s.id = ANY($2::text[]) AND s.state = 'present'
		       AND NOT EXISTS (SELECT 1 FROM geo_areas o
			                    WHERE o.id <> $1 AND s.id = ANY(o.source_ids) AND $3 = ANY(o.features)))`,
		a.ID, a.SourceIDs, string(FeatureOSMData)).Scan(&ok); err != nil {
		return false, fmt.Errorf("sources of area %s: %w", a.ID, err)
	}
	return ok, nil
}

// RequestRefresh is the row action "Aktualisieren", split per feature:
//   - osm_data: it flags the area for a refresh now, whatever auto_update
//     says, and sets the manual marker; ErrAreaWorking while a running
//     attempt serves a refresh already, which refuses the whole action;
//   - offline_map: it sets offline_refresh_requested_at = now(), so that
//     geodata.offline_map rebuilds the area's cells from the newest served
//     build (ActionEffect.Offline); no reconcile flag, no manual marker.
//
// An area with both gets both. ErrNoOSMData for an area with neither.
func RequestRefresh(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		osmData, offline := a.HasFeature(FeatureOSMData), a.HasFeature(FeatureOfflineMap)
		if !osmData && !offline {
			return actionResult{}, ErrNoOSMData
		}
		var res actionResult
		if osmData {
			if err := refuseReRequest(ctx, tx, a, "", true); err != nil {
				return actionResult{}, err
			}
			res.refresh, res.work = true, true
		}
		if offline {
			res.offline, res.offlineRefresh = true, true
		}
		return res, nil
	})
}

// RequestRedownload is "Neu laden": it adds redownload and flags a refresh.
// ErrAreaWorking while a running attempt holds redownload already.
func RequestRedownload(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !a.HasFeature(FeatureOSMData) {
			return actionResult{}, ErrNoOSMData
		}
		if err := refuseReRequest(ctx, tx, a, OpRedownload, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpRedownload}, refresh: true, work: true}, nil
	})
}

// RequestRebuild is "Abgeleitete Daten neu bauen": it adds rebuild and
// bumps the revision. ErrNothingToBuild for an area without derived data
// (HasDerivedData); ErrAreaWorking while a running attempt holds rebuild.
// In download mode the rebuild downloads the area's segments again.
func RequestRebuild(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !HasDerivedData(*a, opts.BuildsSegments) {
			return actionResult{}, ErrNothingToBuild
		}
		if err := refuseReRequest(ctx, tx, a, OpRebuild, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpRebuild}, bump: true, work: true}, nil
	})
}

// HasDerivedData reports whether the area has data this server derives from
// map data, which the admin's rebuild builds again: coverage, routing tiles,
// or BRouter segments when they are built here (buildsSegments).
func HasDerivedData(a Area, buildsSegments bool) bool {
	return a.HasFeature(FeatureCoverage) || a.HasFeature(FeatureRoutingBadRouter) ||
		(buildsSegments && a.HasFeature(FeatureRoutingBRouter))
}

// RequestReimport is "Neu importieren": it adds reimport and bumps the
// revision. ErrAreaWorking while a running attempt holds reimport.
func RequestReimport(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if err := notDeleting(a); err != nil {
			return actionResult{}, err
		}
		if !a.HasFeature(FeatureOSMData) {
			return actionResult{}, ErrNoOSMData
		}
		if err := refuseReRequest(ctx, tx, a, OpReimport, false); err != nil {
			return actionResult{}, err
		}
		return actionResult{addOps: []Op{OpReimport}, bump: true, work: true}, nil
	})
}

// RequestDelete asks for the removal of the area: it adds delete and bumps
// the revision. ErrAreaWorking while a run is applying the area. Asked again
// while the removal waits, an admin's request renews the manual marker; an
// automatic one has nothing to do and gets ErrAreaDeleting. An area with
// offline_map leaves the offline map at once (its cells shrink or go before
// geodata.reconcile removes the row), so the removal gives
// geodata.offline_map work (ActionEffect.Offline).
func RequestDelete(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(ctx context.Context, tx pgx.Tx, a *Area) (actionResult, error) {
		if a.HasOp(OpDelete) && opts.Automatic {
			return actionResult{}, ErrAreaDeleting
		}
		working, err := AreaWorking(ctx, tx, *a)
		if err != nil {
			return actionResult{}, err
		}
		if working {
			return actionResult{}, ErrAreaWorking
		}
		offline := a.HasFeature(FeatureOfflineMap)
		if a.HasOp(OpDelete) {
			// Asked again: only the marker is renewed.
			return actionResult{work: true, offline: offline}, nil
		}
		return actionResult{addOps: []Op{OpDelete}, bump: true, work: true, offline: offline}, nil
	})
}

// Retry is "Erneut versuchen", offered only while work is pending: it
// clears last_error and next_attempt_at, keeps the attempt (which is
// continued) and sets the manual marker. ErrNothingPending otherwise.
func Retry(ctx context.Context, db DB, id string, opts ActionOptions) (Area, error) {
	return applyAction(ctx, db, id, opts, func(_ context.Context, _ pgx.Tx, a *Area) (actionResult, error) {
		if !a.Pending() {
			return actionResult{}, ErrNothingPending
		}
		return actionResult{clearError: true, work: true}, nil
	})
}
