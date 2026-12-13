package dataimport

import (
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// A missing assignment row is conclusive only after reading an intact export.
// Keep the candidates local to this import, keyed by committed target IDs.
type restoredGear struct {
	manifest                           *Manifest
	legacy                             map[string]string
	empty                              map[string]bool
	present, complete, unknownActivity bool
}

func newRestoredGear(manifest *Manifest) *restoredGear {
	return &restoredGear{manifest: manifest, legacy: make(map[string]string), empty: make(map[string]bool)}
}

func (r *restoredGear) recordActivity(row map[string]any, ids *IDMap) {
	id, _ := stringVal(row["id"])
	if id == "" {
		return
	}
	raw, present := row["gear_id"]
	if raw == nil {
		// Before migration 355, the nullable column was authoritative.
		if present || r.manifest.SchemaMigration >= 355 {
			r.empty[id] = true
		}
		return
	}
	if old, ok := stringVal(raw); ok && old != "" {
		if mapped, found := ids.GetIfExists(old); found {
			r.legacy[id] = mapped
		}
	}
}

// A primary row precludes both legacy fallback and known absence, even if
// insertion later fails. Only an actual write can then release this activity.
func (r *restoredGear) recordAssignment(row map[string]any, ids *IDMap) error {
	role, _ := stringVal(row["role_key"])
	for _, known := range gear.Schema.AssignmentRoles {
		if role == known.Key && role != "primary" {
			return nil
		}
	}
	old, _ := stringVal(row["activity_id"])
	id, found := ids.GetIfExists(old)
	if old == "" || !found {
		r.unknownActivity = true
	}
	delete(r.empty, id)
	delete(r.legacy, id)
	// PostgreSQL would default an omitted role to primary.
	if role == "" {
		return errors.New("missing or invalid gear assignment role")
	}
	return nil
}

func (r *restoredGear) finishTable(dec *json.Decoder, rows int) {
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return
	}
	_, err = dec.Token()
	r.complete = errors.Is(err, io.EOF)
	if n, ok := r.manifest.EntityCounts["activity_gear_assignments"]; ok && n != rows {
		r.complete = false
	}
}

func (r *restoredGear) knownEmpty() []string {
	const table = "activity_gear_assignments"
	if r.unknownActivity || slices.Contains(r.manifest.IncompleteTables, table) {
		return nil
	}
	for _, failure := range r.manifest.ExportErrors {
		if failure.Table == table {
			return nil
		}
	}
	if !r.complete && (r.present || r.manifest.SchemaMigration >= 355 || r.manifest.EntityCounts[table] != 0) {
		return nil
	}
	empty := make([]string, 0, len(r.empty))
	for id := range r.empty {
		empty = append(empty, id)
	}
	return empty
}
