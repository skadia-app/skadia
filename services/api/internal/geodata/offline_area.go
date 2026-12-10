package geodata

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// Detail levels of the offline map: the max zoom of an area's tiles in its
// cells (geo_areas.offline_max_zoom). Cells hold zoom 7-15; the dialog offers
// 10-15.
const (
	MinOfflineDetail     = 7
	MaxOfflineDetail     = 15
	DefaultOfflineDetail = 13
)

// Error codes of the offline map on area writes (API 422 bodies, through
// *AreaError).
const (
	// CodeOfflineDetailInvalid: the detail is outside MinOfflineDetail to
	// MaxOfflineDetail; params {min, max}.
	CodeOfflineDetailInvalid = "offline_detail_invalid"
	// CodeOfflineDetailWithoutFeature: a detail for an area that does not
	// have, and does not gain, offline_map.
	CodeOfflineDetailWithoutFeature = "offline_detail_without_feature"
	// CodeOfflineUnavailable: no worker can build the offline map; params
	// {reason} (OfflineNoWorker, OfflineStoreUnwritable).
	CodeOfflineUnavailable = "offline_unavailable"
	// CodeOfflineLegacyConfirmRequired: the area would make the managed
	// offline map replace the manually placed archive, and the admin has
	// not confirmed that yet.
	CodeOfflineLegacyConfirmRequired = "offline_legacy_confirm_required"
	// CodeOfflineNoCells: the area gains offline_map or a new detail, but
	// nothing of its geometry lies within the latitude limit of the map
	// tiles (about ±85.05°), so it has no cells to build.
	CodeOfflineNoCells = "offline_no_cells"
)

// Reasons of CodeOfflineUnavailable.
const (
	// OfflineNoWorker: no live task worker lists the volume offline_map.
	OfflineNoWorker = "no_worker"
	// OfflineStoreUnwritable: a live worker reported a failed write probe of
	// the offline map store, and no worker lists the volume.
	OfflineStoreUnwritable = "store_unwritable"
)

// OfflineGate is the state an area that gains offline_map is checked
// against. The caller computes it outside the area's transaction (the API:
// the worker state from the task workers and the legacy archive from the
// tiles directory) and passes it in ActionOptions.Offline.
type OfflineGate struct {
	// Unavailable is "" when a worker can build the offline map, else the
	// reason of CodeOfflineUnavailable.
	Unavailable string
	// LegacyArchive reports a valid manually placed archive in the tiles
	// directory (offlinemap.LegacyArchive).
	LegacyArchive bool
}

// ActionEffect is the work an action on an area left for the tasks. The
// caller requests the runs once its own transaction has committed.
type ActionEffect struct {
	// Reconcile: geodata.reconcile has work for the area (the action asked
	// for work and the area is pending).
	Reconcile bool
	// Offline: geodata.offline_map has work: the area gained or lost
	// offline_map, its detail changed, it is to be removed while it has the
	// feature, or its offline cells are to be refreshed.
	Offline bool
}

// IsMapOnly reports whether offline_map is the only feature of fs: such an
// area has no work for geodata.reconcile until it is removed.
func IsMapOnly(fs []Feature) bool {
	return len(fs) == 1 && fs[0] == FeatureOfflineMap
}

// withoutOfflineMap returns fs without offline_map: the features
// geodata.reconcile works on.
func withoutOfflineMap(fs []Feature) []Feature {
	out := make([]Feature, 0, len(fs))
	for _, f := range fs {
		if f != FeatureOfflineMap {
			out = append(out, f)
		}
	}
	return out
}

// checkOfflineDetail checks a requested detail level (nil = not given).
func checkOfflineDetail(detail *int) error {
	if detail == nil || (*detail >= MinOfflineDetail && *detail <= MaxOfflineDetail) {
		return nil
	}
	return &AreaError{Code: CodeOfflineDetailInvalid,
		Params:  map[string]any{"min": MinOfflineDetail, "max": MaxOfflineDetail},
		Message: fmt.Sprintf("offline_detail must be %d to %d, got %d", MinOfflineDetail, MaxOfflineDetail, *detail)}
}

// errOfflineDetailWithoutFeature refuses a detail for an area without
// offline_map.
func errOfflineDetailWithoutFeature() error {
	return &AreaError{Code: CodeOfflineDetailWithoutFeature,
		Message: "offline_detail needs the feature offline_map"}
}

// offlineDetail returns the detail an area with features fs stores: nil
// without offline_map (a requested detail is then refused), else the
// requested one, the stored one, or DefaultOfflineDetail in that order.
func offlineDetail(fs []Feature, requested, stored *int) (*int, error) {
	if !slices.Contains(fs, FeatureOfflineMap) {
		if requested != nil {
			return nil, errOfflineDetailWithoutFeature()
		}
		return nil, nil
	}
	switch {
	case requested != nil:
		return new(*requested), nil
	case stored != nil:
		return new(*stored), nil
	}
	return new(DefaultOfflineDetail), nil
}

// checkOfflineCells refuses offline_map for area a, with the features and
// the detail it has after the change, when its geometry has no cells
// (CodeOfflineNoCells). An area without offline_map passes. The callers
// check it only when the area gains the feature or a new detail, so an
// area stored before this check keeps its other edits.
func checkOfflineCells(a Area) error {
	if !a.HasFeature(FeatureOfflineMap) || a.OfflineMaxZoom == nil {
		return nil
	}
	if _, _, ok := offlineSpecOf(a); ok {
		return nil
	}
	return &AreaError{Code: CodeOfflineNoCells,
		Message: "the area lies beyond the latitude limit of the offline map and has no cells"}
}

// offlineCellsChange reports whether an area that had hadOffline at detail
// before gets offline cells to be built by a change to features fs at detail
// after: it gains offline_map or keeps it at another detail.
func offlineCellsChange(hadOffline bool, before *int, fs []Feature, after *int) bool {
	return slices.Contains(fs, FeatureOfflineMap) && (!hadOffline || !sameDetail(before, after))
}

// sameDetail reports whether two stored details are equal (nil = none).
func sameDetail(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// checkOfflineGain checks, inside the transaction tx that writes an area
// gaining offline_map, that the area may gain it under gate (nil skips the
// checks): a worker can build the offline map (CodeOfflineUnavailable), and,
// while a valid legacy archive is served (no managed overview is published
// and the replacement was never confirmed), the admin confirms that the
// managed map will replace it (confirm; CodeOfflineLegacyConfirmRequired
// otherwise). The confirmation is stored in geo_offline_state in tx, so it
// commits with the area; automation never confirms.
func checkOfflineGain(ctx context.Context, tx pgx.Tx, gate *OfflineGate, confirm bool) error {
	if gate == nil {
		return nil
	}
	if gate.Unavailable != "" {
		return &AreaError{Code: CodeOfflineUnavailable, Params: map[string]any{"reason": gate.Unavailable},
			Message: "no worker can build the offline map: " + gate.Unavailable}
	}
	if !gate.LegacyArchive {
		return nil
	}
	var confirmed, managed bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT legacy_replace_confirmed_at IS NOT NULL FROM geo_offline_state), false),
		       EXISTS (SELECT 1 FROM geo_offline_cells WHERE cell = 'overview' AND key IS NOT NULL)`).
		Scan(&confirmed, &managed); err != nil {
		return fmt.Errorf("read the offline map state: %w", err)
	}
	if confirmed || managed {
		return nil
	}
	if !confirm {
		return &AreaError{Code: CodeOfflineLegacyConfirmRequired,
			Message: "the managed offline map replaces the manually placed basemap archive; confirm with confirm_legacy_replace"}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_offline_state (legacy_replace_confirmed_at) VALUES (now())
		ON CONFLICT (singleton) DO UPDATE
		   SET legacy_replace_confirmed_at = COALESCE(geo_offline_state.legacy_replace_confirmed_at, now()),
		       updated_at = now()`); err != nil {
		return fmt.Errorf("store the legacy replacement confirmation: %w", err)
	}
	return nil
}

// clearOfflineErrorsOf runs inside the transaction of an admin action that
// gives area a cells of the offline map to be built for it (added with
// offline_map, the feature gained, its detail changed, also by a planned
// change): it clears error and next_attempt_at of the cells a touches and
// of the overview while none is published, of each one no run holds, as
// "Erneut versuchen" does. A failure left by an attempt for other areas
// then neither counts against a (OfflineFirstRunCheck, the views) nor keeps
// the runs from building the cell for it (a cell waiting for a decision or
// its retry time). A cell a run holds keeps its row; its attempt was made
// without a, so its failure does not count for a either
// (offlineCellRow.errorFor).
func clearOfflineErrorsOf(ctx context.Context, tx pgx.Tx, a Area) error {
	_, cells, _ := offlineSpecOf(a)
	names := make([]string, len(cells))
	for i, c := range cells {
		names[i] = c.String()
	}
	if _, err := tx.Exec(ctx, `
		UPDATE geo_offline_cells SET error = NULL, next_attempt_at = NULL, updated_at = now()
		 WHERE error IS NOT NULL AND working_job_id IS NULL
		   AND (cell = ANY ($1::text[]) OR (cell = $2 AND key IS NULL))`, names, offlinemap.OverviewID); err != nil {
		return fmt.Errorf("clear the offline map errors of area %s: %w", a.ID, err)
	}
	return nil
}
