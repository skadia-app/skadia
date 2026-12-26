CREATE TABLE target_collection_member_reverse_index (
    member_kind TEXT NOT NULL,
    member_id UUID NOT NULL,
    collection_id UUID NOT NULL REFERENCES target_collections(id) ON DELETE CASCADE,
    collection_member_id UUID NOT NULL REFERENCES target_collection_members(id) ON DELETE CASCADE,
    contributes_bounds BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (member_kind, member_id, collection_member_id),
    CHECK (member_kind IN ('course', 'route_publication', 'place', 'region', 'collection', 'privacy_zone', 'tag_zone'))
);

CREATE INDEX idx_target_collection_member_reverse_index_collection ON target_collection_member_reverse_index (collection_id);

INSERT INTO target_collection_member_reverse_index (member_kind, member_id, collection_id, collection_member_id, contributes_bounds)
SELECT member_kind, member_id, collection_id, id, member_kind IN ('course', 'place', 'region', 'collection')
FROM target_collection_members
WHERE removed_at IS NULL
  AND member_id IS NOT NULL
  AND member_kind <> 'external_ref';

ALTER TABLE target_collection_summary_projection
    ADD COLUMN bounds GEOMETRY(Geometry, 4326);

CREATE INDEX idx_target_collection_summary_projection_bounds ON target_collection_summary_projection USING GIST (bounds) WHERE bounds IS NOT NULL AND archived_at IS NULL;

-- Objects of a deleted account count only in its own collections.
WITH deleted_users AS (
    SELECT id FROM users WHERE deleted_at IS NOT NULL
),
public_objects AS (
    SELECT 'place' AS kind, id, geom, owner_user_id FROM target_places WHERE visibility = 'public' AND archived_at IS NULL
    UNION ALL
    SELECT 'region', id, geom, owner_user_id FROM target_regions WHERE visibility = 'public' AND archived_at IS NULL
),
outlines AS (
    SELECT m.collection_id, ST_Envelope(ST_Collect(o.geom)) AS bounds
    FROM target_collection_members m
    JOIN target_collections c ON c.id = m.collection_id
    JOIN public_objects o ON o.kind = m.member_kind AND o.id = m.member_id
    WHERE m.removed_at IS NULL
      AND m.membership_visibility <> 'owner_only'
      AND (NOT EXISTS (SELECT FROM deleted_users d WHERE d.id = o.owner_user_id)
           OR EXISTS (SELECT FROM deleted_users d WHERE d.id = c.owner_user_id))
    GROUP BY m.collection_id
)
UPDATE target_collection_summary_projection p
SET bounds = outlines.bounds
FROM outlines
WHERE p.collection_id = outlines.collection_id;
