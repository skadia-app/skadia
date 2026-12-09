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
// OSM rows the run added, replaced or removed, each as [minLon, minLat,
// maxLon, maxLat], without duplicates, in the order the run changed them.
type ChangedEvent struct {
	BBoxes [][4]float64 `json:"bboxes"`
}

// osmChanges collects the areas of one run whose OSM rows changed
// (StepResult.OSMChanged): applied, failed or stopped after the change, or
// deleted. The steps of a run run one after another, so it needs no lock.
type osmChanges struct {
	bboxes [][4]float64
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
