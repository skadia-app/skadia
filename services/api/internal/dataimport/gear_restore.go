package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// A missing assignment row is conclusive only after reading an intact export.
// Keep the candidates local to this import, keyed by committed target IDs.
type restoredGear struct {
	manifest                           *Manifest
	legacy                             map[string]string
	hasNumbers                         bool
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

// Resolve the component tree in the same transaction as the inserts. Only
// components actually inserted from this archive can be parents. The shared
// ID map also contains UUIDs from unrelated tables.
func restoreComponentParents(ctx context.Context, tx pgx.Tx, userID string, ids map[string]string, refs []deferredFK, result *ImportResult) error {
	parents := make(map[string]string, len(refs))
	var children, targets []string
	for _, ref := range refs {
		parent := ids[normalizeIDKey(ref.oldValue)]
		if parent == "" || parent == ref.rowID {
			result.recordClearedRefs(ref.table, []string{ref.column})
			continue
		}
		parents[ref.rowID] = parent
		children = append(children, ref.rowID)
		targets = append(targets, parent)
	}
	if len(children) == 0 {
		return nil
	}

	// Each walk stops at a root or a previously checked branch. Revisiting
	// a component during the same walk means it is its own ancestor.
	seen := make(map[string]string, len(parents))
	for start := range parents {
		for id := start; id != ""; id = parents[id] {
			if walk, ok := seen[id]; ok {
				if walk == start {
					return errors.New("component parent cycle in backup")
				}
				break
			}
			seen[id] = start
		}
	}

	tag, err := tx.Exec(ctx, `
		UPDATE gear_components AS child
		   SET parent_component_id = parent.id
		  FROM unnest($1::uuid[], $2::uuid[]) AS link(child_id, parent_id)
		  JOIN gear_components parent ON parent.id = link.parent_id
		  WHERE child.id = link.child_id AND child.user_id = $3 AND parent.user_id = $3
	`, children, targets, userID)
	if err != nil {
		return fmt.Errorf("restore component parents: %w", err)
	}
	if tag.RowsAffected() != int64(len(children)) {
		return errors.New("could not restore all component parents for this account")
	}
	return nil
}
