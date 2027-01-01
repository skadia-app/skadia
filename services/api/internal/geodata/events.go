package geodata

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
)

// EventChanged is the key of the event a reconcile run emits when it changed
// rows of the OSM tables. Its payload is ChangedEvent.
const EventChanged = "geodata.changed"

// ChangedEvent is the payload of EventChanged: the bboxes of the areas whose
// OSM rows were added or replaced (osmChanges.areaEnded), each as [minLon,
// minLat, maxLon, maxLat], without duplicates, in the order the run ended the
// areas.
type ChangedEvent struct {
	BBoxes [][4]float64 `json:"bboxes"`
}

// osmChanges collects the areas of one run whose OSM rows changed
// (StepResult.OSMChanged), as the run ends them (areaEnded). The steps of a
// run run one after another, so it needs no lock.
type osmChanges struct {
	bboxes [][4]float64
}

// areaEnded records the area of run when its OSM change is to be reported by
// this run; applied tells that the run applied (or deleted) the area.
//
//   - Map data that was only removed (a deleted area, or one that gave up its
//     map data) is no change to report: the event's recompute would find none
//     there and replace good results with empty ones.
//   - An area the run changed and ended with an outcome (applied, failed,
//     stopped with a recorded error, or left after the run lost it) is
//     reported. A failed area keeps the change in its attempt
//     (Attempt.OSMChanged), so the run that applies it later, with the
//     derived data rebuilt, reports it again.
//   - An applied area whose attempt carries a change of an earlier run is
//     reported: that run handed the area on without reporting it.
//   - An area released for a later run with its attempt written (handedOn:
//     a stop before or during the grid pass, an orderly shutdown) is not
//     reported: its routing tiles are not rebuilt yet, and a report now
//     would let the event's recompute read the old ones and consume the
//     event. The run that applies it reports it.
func (c *osmChanges) areaEnded(run *areaRun, applied bool) {
	if c == nil || run == nil || run.handedOn {
		return
	}
	if run.osmChanged || (applied && run.attempt.OSMChanged) {
		c.add(run.area.BBox)
	}
}

// add records the bbox of an area whose OSM rows changed; a bbox already
// recorded is not added again.
func (c *osmChanges) add(b BBox) {
	lonLat := b.LonLat()
	if !slices.Contains(c.bboxes, lonLat) {
		c.bboxes = append(c.bboxes, lonLat)
	}
}

// emitChanged emits EventChanged once with the bboxes the run collected,
// through ReconcileConfig.EmitEvent. Nothing is emitted without a change or
// without the hook. It runs on a context that is not cancelled with the run,
// so that a run stopped in order still emits what it changed; a failure is
// logged and does not fail the run.
func (r *Reconciler) emitChanged(ctx context.Context, c *osmChanges) {
	if r.cfg.EmitEvent == nil || c == nil || len(c.bboxes) == 0 {
		return
	}
	payload, err := json.Marshal(ChangedEvent{BBoxes: c.bboxes})
	if err != nil {
		slog.Warn("geodata: encoding the map data change failed", "error", err)
		return
	}
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := r.cfg.EmitEvent(ectx, EventChanged, payload); err != nil {
		slog.Warn("geodata: reporting the map data change failed", "bboxes", len(c.bboxes), "error", err)
		return
	}
	slog.Info("geodata: map data change reported", "bboxes", len(c.bboxes))
}
