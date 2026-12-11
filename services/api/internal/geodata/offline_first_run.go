package geodata

import (
	"context"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// OfflineFirstRunCheck is the FirstRunCheck of the feature offline_map,
// served by geodata.offline_map and not by geodata.reconcile. Both tasks
// apply it (ReconcileConfig.FirstRunChecks, and NotifyRequestedAreasReady
// from OfflineConfig.AfterRun), so that a requester hears of an area once,
// when its reconcile work and its offline map have both settled, whichever
// task finishes last. The request lists derive the state of a linked area
// with it as well.
//
// An area without offline_map has nothing to wait for: settled, not
// failed. One whose geometry has no cells (it lies beyond the projection's
// limit) never gets a served offline map (OfflineAreaState.Ready): settled
// and failed. Otherwise the overview and every cell of the area are looked
// at:
//   - one that holds an archive for the area (a published overview; a cell
//     whose inputs contain the area) counts as done, also while a run
//     rebuilds it or after a later attempt failed, since the area's tiles
//     stay served;
//   - one without such an archive that a run builds right now, or that
//     waits for its first attempt, is not settled;
//   - one without such an archive whose last attempt failed for the area
//     (offlineCellRow.errorFor: the attempt had the area among its inputs,
//     or the cell waits for an admin's decision) is settled and failed (the
//     same rule as the reconcile work, reconcileOutcome: the first attempt
//     decides the outcome a requester is told); a failure of an attempt
//     made before the area touched the cell leaves it waiting for its own
//     attempt.
//
// When the offline map is not settled and no task worker can build it
// (OfflineWorkerState: no worker lists the volume offline_map for a day,
// or the live workers found the store unwritable), the area counts as
// settled and failed. Such an area cannot get its map until an admin fixes
// the installation, so its requester is told that it was not set up
// instead of waiting without end; the area dialog refuses to add the
// feature in that state (offline_unavailable), so this only meets areas
// whose workers went away later. The request list derives its state on
// read and shows the area ready once a worker built the map after all.
func OfflineFirstRunCheck(ctx context.Context, q Querier, a Area) (settled, failed bool, err error) {
	if !a.HasFeature(FeatureOfflineMap) {
		return true, false, nil
	}
	// The feature comes with its detail (geo_areas_offline_feature_check),
	// so a miss here is an area without cells.
	ref, cells, ok := offlineCellsOf(a)
	if !ok {
		return true, true, nil
	}
	names := make([]string, 0, len(cells)+1)
	names = append(names, offlinemap.OverviewID)
	for _, c := range cells {
		names = append(names, c.String())
	}
	rows, err := loadOfflineCellsNamed(ctx, q, names)
	if err != nil {
		return false, false, err
	}
	settled = true
	for _, name := range names {
		r := rows[name]
		done := r != nil && r.Key != nil && (name == offlinemap.OverviewID || slices.Contains(r.Inputs, ref))
		switch {
		case done:
		case r != nil && r.WorkingJobID == nil && r.errorFor(ref):
			failed = true
		default:
			settled = false
		}
	}
	if settled {
		return true, failed, nil
	}
	unavailable, err := OfflineWorkerState(ctx, q)
	if err != nil {
		return false, false, err
	}
	if unavailable != "" {
		return true, true, nil
	}
	return false, false, nil
}
