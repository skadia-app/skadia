package dataimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// restoredTagIndex maps backup tag names from Phase 2 to their target tag UUIDs.
// Exact case-sensitive names are resolved first; case-insensitive lookup is
// allowed only when no two distinct backup tag names share the same folded key.
// Live local tag names are resolved from DB by target tag UUID in later phases;
// targetNamesByID records which target IDs belong to imported tags. Its names
// are only used as a fallback without a DB transaction.
type restoredTagIndex struct {
	legacyConditionNames bool
	legacySystemRules    bool
	byExactName          map[string]string
	byLowerName          map[string]string
	lowerExactOwner      map[string]string
	ambiguousLower       map[string]bool
	targetNamesByID      map[string]string
}

type restoredTagRecord struct {
	backupName string
	targetID   string
	targetName string
}

func newRestoredTagIndex() *restoredTagIndex {
	return &restoredTagIndex{
		byExactName:     make(map[string]string),
		byLowerName:     make(map[string]string),
		lowerExactOwner: make(map[string]string),
		ambiguousLower:  make(map[string]bool),
		targetNamesByID: make(map[string]string),
	}
}

func (idx *restoredTagIndex) isEmpty() bool {
	return idx == nil || len(idx.byExactName) == 0
}

func (idx *restoredTagIndex) record(backupName, targetID, targetName string) {
	if idx == nil || backupName == "" || targetID == "" {
		return
	}
	normID := normalizeIDKey(targetID)
	idx.byExactName[backupName] = normID
	if targetName != "" {
		idx.targetNamesByID[normID] = targetName
	}
	lowerKey := strings.ToLower(strings.TrimSpace(backupName))
	if lowerKey == "" {
		return
	}
	if idx.ambiguousLower[lowerKey] {
		return
	}
	if prevOwner, exists := idx.lowerExactOwner[lowerKey]; exists {
		if prevOwner != backupName || idx.byLowerName[lowerKey] != normID {
			delete(idx.byLowerName, lowerKey)
			idx.ambiguousLower[lowerKey] = true
		}
		return
	}
	idx.lowerExactOwner[lowerKey] = backupName
	idx.byLowerName[lowerKey] = normID
}

// resolveTargetTagID resolves a backup tag name to its mapped target tag UUID.
// Exact case-sensitive match is checked first (then exact trimmed match);
// case-insensitive fallback is permitted only when unambiguous.
func (idx *restoredTagIndex) resolveTargetTagID(name string) (string, bool) {
	if idx == nil || name == "" {
		return "", false
	}
	if id, ok := idx.byExactName[name]; ok {
		return id, true
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", false
	}
	if trimmed != name {
		if id, ok := idx.byExactName[trimmed]; ok {
			return id, true
		}
	}
	lowerKey := strings.ToLower(trimmed)
	if idx.ambiguousLower[lowerKey] {
		return "", false
	}
	id, ok := idx.byLowerName[lowerKey]
	return id, ok
}

// isAmbiguousLower reports whether two or more distinct backup tag names shared
// the same case-folded key during Phase 2 restoration.
func (idx *restoredTagIndex) isAmbiguousLower(name string) bool {
	if idx == nil {
		return false
	}
	lowerKey := strings.ToLower(strings.TrimSpace(name))
	if lowerKey == "" {
		return false
	}
	return idx.ambiguousLower[lowerKey]
}

func (r *ImportResult) recordRestoredTag(backupName, targetID, targetName string) {
	if r == nil || backupName == "" || targetID == "" {
		return
	}
	if r.restoredTags == nil {
		r.restoredTags = newRestoredTagIndex()
	}
	r.restoredTags.record(backupName, targetID, targetName)
}

func resolveLiveTagNamesTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	tagIDs []string,
	idx *restoredTagIndex,
) (map[string]string, error) {
	if len(tagIDs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(tagIDs))
	if tx == nil || strings.TrimSpace(userID) == "" {
		if idx != nil {
			for _, id := range tagIDs {
				norm := normalizeIDKey(id)
				if name, ok := idx.targetNamesByID[norm]; ok && name != "" {
					out[norm] = name
				}
			}
		}
		return out, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT lower(id::text), name FROM tags WHERE user_id = $1 AND id = ANY($2::uuid[])`,
		userID, tagIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("resolve live tag names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan live tag name: %w", err)
		}
		if name != "" {
			out[id] = name
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate live tag names: %w", err)
	}
	return out, nil
}

// rewriteActivityTagsTx rewrites backup tag names in activities.tags to the
// current authoritative local tag names resolved by mapped target tag IDs
// inside tx, deduplicating any resulting duplicates while preserving order.
func rewriteActivityTagsTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	row map[string]any,
	restoredTags *restoredTagIndex,
) error {
	if restoredTags == nil || restoredTags.isEmpty() {
		return nil
	}
	raw, ok := row["tags"]
	if !ok || raw == nil {
		return nil
	}
	items, ok := valueSlice(raw)
	if !ok || len(items) == 0 {
		return nil
	}

	resolvedIDs := make([]string, len(items))
	uniqueIDs := make([]string, 0, len(items))
	seenID := make(map[string]bool, len(items))
	for i, item := range items {
		if item == nil {
			continue
		}
		name := fmt.Sprint(item)
		if targetID, found := restoredTags.resolveTargetTagID(name); found {
			resolvedIDs[i] = targetID
			if !seenID[targetID] {
				seenID[targetID] = true
				uniqueIDs = append(uniqueIDs, targetID)
			}
		}
	}
	if len(uniqueIDs) == 0 {
		return nil
	}

	liveNames, err := resolveLiveTagNamesTx(ctx, tx, userID, uniqueIDs, restoredTags)
	if err != nil {
		return err
	}

	rewritten := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	changed := false
	for i, item := range items {
		if item == nil {
			continue
		}
		name := fmt.Sprint(item)
		target := name
		if id := resolvedIDs[i]; id != "" {
			liveName := liveNames[id]
			if liveName == "" {
				// Mapped target tag no longer exists (e.g. deleted concurrently
				// after Phase 2); omit it instead of re-introducing a stale name.
				changed = true
				continue
			}
			if liveName != name {
				changed = true
			}
			target = liveName
		}
		if !seen[target] {
			seen[target] = true
			rewritten = append(rewritten, target)
		} else {
			changed = true
		}
	}
	if changed {
		row["tags"] = rewritten
	}
	return nil
}

// rewriteActivityTags is a convenience wrapper for unit tests without a DB tx.
func rewriteActivityTags(row map[string]any, restoredTags *restoredTagIndex) {
	_ = rewriteActivityTagsTx(context.Background(), nil, "", row, restoredTags)
}
