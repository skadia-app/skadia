-- Record the owning activity of original files.

CREATE INDEX IF NOT EXISTS idx_user_files_replaced_by
    ON user_files (replaced_by)
    WHERE replaced_by IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_activities_file_id
    ON activities (file_id)
    WHERE file_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_activities_sidecar_file_id
    ON activities (sidecar_file_id)
    WHERE sidecar_file_id IS NOT NULL;

-- Step 1: Linked originals (activities.file_id).
-- When multiple activities reference the same record, the whole recording
-- (parent_id IS NULL) wins before legs, then earliest created_at, then id.
-- Linked originals are set active (unless purging) with replaced_by cleared.
WITH linked_owner AS (
    SELECT DISTINCT ON (a.file_id, a.user_id)
        a.file_id,
        a.user_id,
        a.id AS activity_id
    FROM activities a
    WHERE a.file_id IS NOT NULL
    ORDER BY
        a.file_id,
        a.user_id,
        (a.parent_id IS NOT NULL) ASC,
        a.created_at ASC NULLS LAST,
        a.id ASC
)
UPDATE user_files f
SET parent_type = CASE
        WHEN f.parent_id IS NULL
          OR f.parent_type IS NULL
          OR (f.parent_type = 'activity' AND NOT EXISTS (
                SELECT 1 FROM activities owner
                WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
              ))
        THEN 'activity'
        ELSE f.parent_type
    END,
    parent_id = CASE
        WHEN f.parent_id IS NULL
          OR f.parent_type IS NULL
          OR (f.parent_type = 'activity' AND NOT EXISTS (
                SELECT 1 FROM activities owner
                WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
              ))
        THEN lo.activity_id
        ELSE f.parent_id
    END,
    status = CASE WHEN f.status <> 'purging' THEN 'active' ELSE f.status END,
    replaced_by = NULL,
    updated_at = NOW()
FROM linked_owner lo
WHERE f.id = lo.file_id
  AND f.user_id = lo.user_id
  AND f.file_type = 'activity'
  AND (
      f.status NOT IN ('active', 'purging')
      OR f.replaced_by IS NOT NULL
      OR f.parent_id IS NULL
      OR f.parent_type IS NULL
      OR (f.parent_type = 'activity' AND NOT EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          ))
  );

-- Step 2: Predecessors via replaced_by within the same account.
WITH RECURSIVE owned_chain(file_id, user_id, owner_id, visited, depth) AS (
    SELECT f.id, f.user_id, f.parent_id, ARRAY[f.id], 0
    FROM user_files f
    WHERE f.file_type = 'activity'
      AND f.parent_type = 'activity'
      AND f.parent_id IS NOT NULL
      AND EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          )
    UNION ALL
    SELECT prev.id, prev.user_id, c.owner_id, c.visited || prev.id, c.depth + 1
    FROM owned_chain c
    JOIN user_files prev
      ON prev.replaced_by = c.file_id
     AND prev.user_id = c.user_id
     AND prev.file_type = 'activity'
    WHERE c.depth < 1000
      AND NOT (prev.id = ANY(c.visited))
      AND (
          prev.parent_id IS NULL
          OR prev.parent_type IS NULL
          OR (prev.parent_type = 'activity' AND NOT EXISTS (
                SELECT 1 FROM activities owner
                WHERE owner.id = prev.parent_id AND owner.user_id = prev.user_id
              ))
      )
),
resolved AS (
    SELECT DISTINCT ON (file_id, user_id)
        file_id,
        user_id,
        owner_id
    FROM owned_chain
    WHERE depth > 0
    ORDER BY file_id, user_id, depth ASC, owner_id ASC
)
UPDATE user_files f
SET parent_type = 'activity',
    parent_id = r.owner_id,
    updated_at = NOW()
FROM resolved r
WHERE f.id = r.file_id
  AND f.user_id = r.user_id
  AND f.file_type = 'activity'
  AND (
      f.parent_id IS NULL
      OR f.parent_type IS NULL
      OR (f.parent_type = 'activity' AND NOT EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          ))
  );

-- Step 3: Unlinked originals whose file_hash matches an activity in the same account.
WITH hash_owner AS (
    SELECT DISTINCT ON (a.user_id, a.file_hash)
        a.user_id,
        a.file_hash,
        a.id AS activity_id
    FROM activities a
    WHERE a.file_hash IS NOT NULL
      AND a.file_hash <> ''
    ORDER BY
        a.user_id,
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
WHERE f.user_id = ho.user_id
  AND f.file_type = 'activity'
  AND f.file_hash = ho.file_hash
  AND NOT EXISTS (
        SELECT 1 FROM activities la
        WHERE la.user_id = f.user_id AND la.file_id = f.id
      )
  AND (
      f.parent_id IS NULL
      OR f.parent_type IS NULL
      OR (f.parent_type = 'activity' AND NOT EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          ))
  );

-- Step 4: Propagate replaced_by from originals matched in step 3.
WITH RECURSIVE owned_chain(file_id, user_id, owner_id, visited, depth) AS (
    SELECT f.id, f.user_id, f.parent_id, ARRAY[f.id], 0
    FROM user_files f
    WHERE f.file_type = 'activity'
      AND f.parent_type = 'activity'
      AND f.parent_id IS NOT NULL
      AND EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          )
    UNION ALL
    SELECT prev.id, prev.user_id, c.owner_id, c.visited || prev.id, c.depth + 1
    FROM owned_chain c
    JOIN user_files prev
      ON prev.replaced_by = c.file_id
     AND prev.user_id = c.user_id
     AND prev.file_type = 'activity'
    WHERE c.depth < 1000
      AND NOT (prev.id = ANY(c.visited))
      AND (
          prev.parent_id IS NULL
          OR prev.parent_type IS NULL
          OR (prev.parent_type = 'activity' AND NOT EXISTS (
                SELECT 1 FROM activities owner
                WHERE owner.id = prev.parent_id AND owner.user_id = prev.user_id
              ))
      )
),
resolved AS (
    SELECT DISTINCT ON (file_id, user_id)
        file_id,
        user_id,
        owner_id
    FROM owned_chain
    WHERE depth > 0
    ORDER BY file_id, user_id, depth ASC, owner_id ASC
)
UPDATE user_files f
SET parent_type = 'activity',
    parent_id = r.owner_id,
    updated_at = NOW()
FROM resolved r
WHERE f.id = r.file_id
  AND f.user_id = r.user_id
  AND f.file_type = 'activity'
  AND (
      f.parent_id IS NULL
      OR f.parent_type IS NULL
      OR (f.parent_type = 'activity' AND NOT EXISTS (
            SELECT 1 FROM activities owner
            WHERE owner.id = f.parent_id AND owner.user_id = f.user_id
          ))
  );
