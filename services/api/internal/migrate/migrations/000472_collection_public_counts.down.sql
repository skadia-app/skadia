ALTER TABLE target_collection_summary_projection
    ADD COLUMN public_member_count INTEGER NOT NULL DEFAULT 0 CHECK (public_member_count >= 0),
    ADD COLUMN public_counts_by_kind JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN public_counts_by_role JSONB NOT NULL DEFAULT '{}'::jsonb;

WITH public_members AS (
    SELECT m.collection_id, m.member_kind, COALESCE(NULLIF(m.role, ''), 'member') AS role_key
    FROM target_collection_members m
    WHERE m.removed_at IS NULL
      AND m.membership_visibility <> 'owner_only'
      AND CASE m.member_kind
          WHEN 'place' THEN EXISTS (SELECT 1 FROM target_places p WHERE p.id = m.member_id AND p.visibility = 'public' AND p.archived_at IS NULL)
          WHEN 'region' THEN EXISTS (SELECT 1 FROM target_regions r WHERE r.id = m.member_id AND r.visibility = 'public' AND r.archived_at IS NULL)
          WHEN 'collection' THEN EXISTS (SELECT 1 FROM target_collections c WHERE c.id = m.member_id AND c.visibility = 'public' AND c.archived_at IS NULL)
          WHEN 'course' THEN EXISTS (SELECT 1 FROM segments s WHERE s.id = m.member_id AND s.visibility = 'public')
          WHEN 'route_publication' THEN EXISTS (
              SELECT 1
              FROM route_course_publications rcp
              JOIN segments s ON s.id = rcp.course_segment_id
              WHERE rcp.id = m.member_id AND rcp.retired_at IS NULL AND s.visibility = 'public'
          )
          WHEN 'external_ref' THEN m.membership_visibility = 'public_safe'
          ELSE false
      END
),
kinds AS (
    SELECT collection_id, SUM(n)::int AS total, jsonb_object_agg(member_kind, n) AS counts
    FROM (SELECT collection_id, member_kind, COUNT(*)::int AS n FROM public_members GROUP BY 1, 2) k
    GROUP BY collection_id
),
roles AS (
    SELECT collection_id, jsonb_object_agg(role_key, n) AS counts
    FROM (SELECT collection_id, role_key, COUNT(*)::int AS n FROM public_members GROUP BY 1, 2) r
    GROUP BY collection_id
)
UPDATE target_collection_summary_projection p
SET public_member_count = kinds.total,
    public_counts_by_kind = kinds.counts,
    public_counts_by_role = roles.counts
FROM kinds
JOIN roles USING (collection_id)
WHERE p.collection_id = kinds.collection_id;
