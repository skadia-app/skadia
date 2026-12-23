package dataimport

import (
	"log/slog"
	"maps"
	"slices"
	"time"
)

// prepareRow transforms a raw export row into a values map ready for INSERT:
//   - replaces user column with target userID
//   - remaps PK through IDMap (generating a new UUID)
//   - remaps FK columns; deferred FKs are set to nil and recorded
//   - clears optional references whose target was not imported and records
//     the column in clearedRefsOut (may be nil)
//   - applies table-specific field overrides
//   - remaps embedded UUIDs in JSONB columns
func (e *Engine) prepareRow(
	spec tableSpec,
	row map[string]any,
	idMap *IDMap,
	userID string,
	insertCols []string,
	deferredFKsOut *[]deferredFK,
	clearedRefsOut *[]string,
) map[string]any {
	out := make(map[string]any, len(row))
	maps.Copy(out, row)

	// 1. User column.
	if userCol := getUserCol(spec); userCol != "" {
		out[userCol] = userID
	}

	// 2. PK remap.
	if spec.PKField != "" && spec.Name != "user_map_layers" {
		if oldID, ok := stringVal(out[spec.PKField]); ok && oldID != "" {
			out[spec.PKField] = idMap.Get(oldID)
		}
	}

	// 3. FK fields remap (skip deferred ones).
	for _, fk := range spec.FKFields {
		if isDeferred(spec, fk) {
			continue
		}
		val := out[fk]
		if val == nil {
			continue
		}
		if oldRef, ok := stringVal(val); ok && oldRef != "" {
			// File-reference columns: use GetIfExists to avoid phantom UUIDs
			// for files that weren't in the export.
			// Required references resolve the same way: a target that was
			// not imported becomes NULL, and insertRow skips the row.
			if isFileRefColumn(spec.Name, fk) || isRequiredRefColumn(spec.Name, fk) {
				if newRef, exists := idMap.GetIfExists(oldRef); exists {
					out[fk] = newRef
				} else {
					out[fk] = nil // Target missing from the export or not imported
				}
			} else if isOptionalRefColumn(spec.Name, fk) {
				if newRef, exists := idMap.GetIfExists(oldRef); exists {
					out[fk] = newRef
				} else {
					// Per row at Debug only; the caller aggregates the
					// counts into one warning per table and column.
					slog.Debug("dataimport: optional reference not in import, cleared",
						"table", spec.Name, "column", fk)
					out[fk] = nil
					if clearedRefsOut != nil {
						*clearedRefsOut = append(*clearedRefsOut, fk)
					}
				}
			} else {
				out[fk] = idMap.Get(oldRef)
			}
		}
	}

	// 4. Deferred FKs: set to nil and record for later resolution.
	if spec.PKField != "" {
		for _, fk := range spec.Deferred {
			val := out[fk]
			if val == nil {
				continue
			}
			oldRef, ok := stringVal(val)
			if !ok || oldRef == "" {
				out[fk] = nil
				continue
			}
			// The row's new PK has already been set in step 2.
			newPK, _ := stringVal(out[spec.PKField])
			*deferredFKsOut = append(*deferredFKsOut, deferredFK{
				table:    spec.Name,
				rowID:    newPK,
				column:   fk,
				oldValue: oldRef,
			})
			out[fk] = nil
		}
	}

	// 5. file_attachments: remap entity_id.
	if spec.Name == "file_attachments" {
		if oldEntityID, ok := stringVal(out["entity_id"]); ok && oldEntityID != "" {
			if newEntityID, exists := idMap.GetIfExists(oldEntityID); exists {
				out["entity_id"] = newEntityID
			} else {
				out["entity_id"] = nil
			}
		}
	}

	// 6. deleted_at → nil.
	if _, has := out["deleted_at"]; has {
		out["deleted_at"] = nil
	}

	// 7. oauth_connections: sanitise sensitive fields.
	if spec.Name == "oauth_connections" {
		out["access_token"] = nil
		out["refresh_token"] = nil
		out["token_expiry"] = nil
		out["status"] = "reconnection_required"
	}
	switch spec.Name {
	case "activity_photos":
		// Imported originals get a fresh local processing attempt. A previous
		// server's source identity/revision cannot suppress the new account.
		out["clip_embedding_error"] = nil
		out["clip_embedding_error_file_id"] = nil
		out["clip_embedding_error_file_updated_at"] = nil
	case "activity_edits":
		if payload, ok := out["edit_data"].(map[string]any); ok && out["edit_type"] == "split" {
			// Only remap split references. The timestamps, hash and other
			// evidence belong to the recording and are unchanged by restore.
			data := maps.Clone(payload)
			for _, key := range []string{"original_activity_id", "new_activity_id", "source_activity_id", "source_file_id"} {
				if old, ok := stringVal(data[key]); ok && old != "" {
					mapped, _ := idMap.GetIfExists(old)
					data[key] = mapped
				}
			}
			if data["source_activity_id"] == "" {
				data["source_file_id"] = ""
			}
			out["edit_data"] = data
		}
	case "segments":
		out["visibility"] = "private"
		out["access_scope_id"] = nil
		out["zone_hidden_at"] = nil
	case "workshop_accounts":
		// Activation and preview revisions are local to the destination.
		out["taken_over_at"] = nil
		out["revision"] = 0
	case "chat_sessions":
		// A per-session write-trust grant is consent given in the source
		// account; the imported account confirms each write again. The
		// foreign-content marker is kept because it only tightens checks.
		out["auto_confirm_identity"] = nil
	default:
		prepareTargetImportRow(spec.Name, out, idMap, userID)
	}

	if _, ok := out["metric_meta"]; ok && isHealthTable(spec.Name) {
		out["metric_meta"] = healthProvenance(out, time.Now())
	}

	return out
}

// walkAndRemap recursively traverses a JSONB value (decoded as any) and
// replaces any string value whose key is listed in jsonbRemapKeys with
// its IDMap-mapped counterpart.
func walkAndRemap(val any, idMap *IDMap) any {
	switch v := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			// Check if this key is a remap target across any table.
			if isJSONBRemapKey(k) {
				if s, ok := stringVal(child); ok && s != "" {
					if mapped, exists := idMap.GetIfExists(s); exists {
						out[k] = mapped
					} else {
						out[k] = child // preserve original — entity not in export
					}
					continue
				}
			}
			out[k] = walkAndRemap(child, idMap)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = walkAndRemap(item, idMap)
		}
		return out
	default:
		return val
	}
}

// isJSONBRemapKey reports whether key is a UUID-bearing key that must be
// remapped during JSONB traversal. Keys are defined in jsonbRemapKeys.
func isJSONBRemapKey(key string) bool {
	return jsonbRemapKeys[key]
}

// isDeferred reports whether col appears in spec.Deferred.
func isDeferred(spec tableSpec, col string) bool {
	return slices.Contains(spec.Deferred, col)
}

// extractOldID returns the original (pre-remap) PK value from a raw export row.
// After prepareRow the PK is already replaced; callers should pass the raw row.
func extractOldID(row map[string]any, spec tableSpec) string {
	if spec.Name == "user_map_layers" {
		return ""
	} // Numeric IDs stay out of the UUID map.
	if spec.PKField == "" {
		return ""
	}
	id, _ := stringVal(row[spec.PKField])
	return id
}

// stringVal asserts val as string. Returns ("", false) for nil or non-string.
func stringVal(val any) (string, bool) {
	if val == nil {
		return "", false
	}
	s, ok := val.(string)
	return s, ok
}
