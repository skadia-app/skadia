package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ActivityOriginalUnownedSQL returns a SQL predicate that is true when the
// user_files row referenced by alias has no living activity owner in its
// account.
func ActivityOriginalUnownedSQL(alias string) string {
	return `(` + alias + `.parent_id IS NULL
		OR ` + alias + `.parent_type IS NULL
		OR (` + alias + `.parent_type = 'activity' AND NOT EXISTS (
			SELECT 1 FROM activities owner
			WHERE owner.id = ` + alias + `.parent_id AND owner.user_id = ` + alias + `.user_id
		)))`
}

// BackfillActivityOriginalOwnersTx records the owning activity of original
// files (file_type = 'activity') within one account, preserving any owner
// whose activity still exists.
func BackfillActivityOriginalOwnersTx(ctx context.Context, tx pgx.Tx, userID string) error {
	unownedF := ActivityOriginalUnownedSQL("f")
	unownedPrev := ActivityOriginalUnownedSQL("prev")

	// Step 1: linked originals (activities.file_id).
	if _, err := tx.Exec(ctx, `
		WITH linked_owner AS (
			SELECT DISTINCT ON (a.file_id)
				a.file_id,
				a.id AS activity_id
			FROM activities a
			WHERE a.user_id = $1
			  AND a.file_id IS NOT NULL
			ORDER BY
				a.file_id,
				(a.parent_id IS NOT NULL) ASC,
				a.created_at ASC NULLS LAST,
				a.id ASC
		)
		UPDATE user_files f
		SET parent_type = CASE WHEN `+unownedF+` THEN 'activity' ELSE f.parent_type END,
			parent_id = CASE WHEN `+unownedF+` THEN lo.activity_id ELSE f.parent_id END,
			status = CASE WHEN f.status <> 'purging' THEN 'active' ELSE f.status END,
			replaced_by = NULL,
			updated_at = NOW()
		FROM linked_owner lo
		WHERE f.user_id = $1
		  AND f.id = lo.file_id
		  AND f.file_type = 'activity'
		  AND (
			  f.status NOT IN ('active', 'purging')
			  OR f.replaced_by IS NOT NULL
			  OR `+unownedF+`
		  )`, userID); err != nil {
		return fmt.Errorf("record linked activity original owners: %w", err)
	}

	propagateReplacedBy := `
		WITH RECURSIVE owned_chain(file_id, owner_id, visited, depth) AS (
			SELECT f.id, f.parent_id, ARRAY[f.id], 0
			FROM user_files f
			WHERE f.user_id = $1
			  AND f.file_type = 'activity'
			  AND f.parent_type = 'activity'
			  AND f.parent_id IS NOT NULL
			  AND EXISTS (
					SELECT 1 FROM activities owner
					WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
				  )
			UNION ALL
			SELECT prev.id, c.owner_id, c.visited || prev.id, c.depth + 1
			FROM owned_chain c
			JOIN user_files prev
			  ON prev.replaced_by = c.file_id
			 AND prev.user_id = $1
			 AND prev.file_type = 'activity'
			WHERE c.depth < 1000
			  AND NOT (prev.id = ANY(c.visited))
			  AND ` + unownedPrev + `
		),
		resolved AS (
			SELECT DISTINCT ON (file_id)
				file_id,
				owner_id
			FROM owned_chain
			WHERE depth > 0
			ORDER BY file_id, depth ASC, owner_id ASC
		)
		UPDATE user_files f
		SET parent_type = 'activity',
			parent_id = r.owner_id,
			updated_at = NOW()
		FROM resolved r
		WHERE f.user_id = $1
		  AND f.id = r.file_id
		  AND f.file_type = 'activity'
		  AND ` + unownedF

	// Step 2: predecessors via replaced_by.
	if _, err := tx.Exec(ctx, propagateReplacedBy, userID); err != nil {
		return fmt.Errorf("record replaced_by activity original owners: %w", err)
	}

	// Step 3: unlinked originals matching an activity's file_hash in the same account.
	if _, err := tx.Exec(ctx, `
		WITH hash_owner AS (
			SELECT DISTINCT ON (a.file_hash)
				a.file_hash,
				a.id AS activity_id
			FROM activities a
			WHERE a.user_id = $1
			  AND a.file_hash IS NOT NULL
			  AND a.file_hash <> ''
			ORDER BY
				a.file_hash,
				(a.parent_id IS NOT NULL) ASC,
				a.created_at ASC NULLS LAST,
				a.id ASC
		)
		UPDATE user_files f
		SET parent_type = 'activity',
			parent_id = ho.activity_id,
			updated_at = NOW()
		FROM hash_owner ho
		WHERE f.user_id = $1
		  AND f.file_type = 'activity'
		  AND f.file_hash = ho.file_hash
		  AND NOT EXISTS (
				SELECT 1 FROM activities la
				WHERE la.user_id = $1 AND la.file_id = f.id
			  )
		  AND `+unownedF, userID); err != nil {
		return fmt.Errorf("record hash-matched activity original owners: %w", err)
	}

	// Step 4: propagate replaced_by from originals matched in step 3.
	if _, err := tx.Exec(ctx, propagateReplacedBy, userID); err != nil {
		return fmt.Errorf("record replaced_by activity original owners (pass 2): %w", err)
	}

	return nil
}
