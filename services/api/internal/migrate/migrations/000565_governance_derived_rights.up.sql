-- Derives the stored governance rights anew, by the rules the API applies from
-- this version on. Roles, bindings and scopes stay as they are.
--
-- A role gives its permissions on the objects that the bindings of its scope
-- name, while role, binding and scope count. The owner of a scope gives every
-- permission with a role. Anyone else gives what the owner gave them in the
-- scope, needs the right to manage roles from the owner to do so and never
-- gives that right. The owner of an object passes on every permission with a
-- binding. Anyone else passes on what the owner's bindings give them through
-- roles from the owner of the scope, under the same two conditions. A role or
-- binding from somebody other than the owner rests only on roles and owner
-- bindings that are older than it.

-- The lock the API takes for changes to scopes, roles and bindings.
SELECT pg_advisory_xact_lock(7379557490577399560);

-- An API process of an earlier version does not take that lock. The table
-- locks make its changes wait until the migration is done; reading goes on.
-- Such a change may hold one of the tables and need another. The migration
-- therefore waits only briefly, well below the server's deadlock_timeout
-- (one second by default), then lets go of all four and tries again.
DO $$
BEGIN
    LOOP
        BEGIN
            SET LOCAL lock_timeout = '500ms';
            LOCK TABLE governance_scopes, governance_actor_roles,
                governance_scope_target_bindings, governance_actor_target_projection
                IN SHARE ROW EXCLUSIVE MODE;
            EXIT;
        EXCEPTION WHEN lock_not_available THEN
            PERFORM pg_sleep(0.1);
        END;
    END LOOP;
END
$$;
SET LOCAL lock_timeout = DEFAULT;

DELETE FROM governance_actor_target_projection;

-- The rights on one object do not depend on those on another, so they are
-- worked out object by object. What the owner's bindings give a role holder
-- (authority) is kept once for each permission and the time it counts from,
-- and what they give the author of a binding (held) is worked out once for
-- each author and time of binding.
INSERT INTO governance_actor_target_projection (
    actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id,
    permissions, permissions_scope, valid_from, valid_until
)
SELECT rights.*
FROM (SELECT DISTINCT target_kind, target_id FROM (SELECT b.target_kind, b.target_id FROM governance_scope_target_bindings b) named) t
CROSS JOIN LATERAL (
    WITH grants AS (
        SELECT r.actor_type, r.actor_user_id, r.actor_ref, r.scope_id,
                b.target_kind, b.target_id, b.permissions_scope, p.permission,
                GREATEST(r.valid_from, b.valid_from, s.valid_from) AS valid_from,
                LEAST(r.valid_until, b.valid_until, s.valid_until, may_grant.valid_until, given.valid_until) AS valid_until,
                r.created_at AS granted_at, b.created_at AS bound_at, b.created_by AS bound_by,
                author.owns_scope AS granted_by_owner,
                COALESCE(b.created_by = CASE b.target_kind
                WHEN 'place' THEN (SELECT o.owner_user_id FROM target_places o WHERE o.id = b.target_id)
                WHEN 'region' THEN (SELECT o.owner_user_id FROM target_regions o WHERE o.id = b.target_id)
                WHEN 'collection' THEN (SELECT o.owner_user_id FROM target_collections o WHERE o.id = b.target_id)
                WHEN 'course' THEN (SELECT o.created_by FROM segments o WHERE o.id = b.target_id)
                WHEN 'route_publication' THEN (SELECT o.actor_user_id FROM route_course_publications o WHERE o.id = b.target_id)
                WHEN 'privacy_zone' THEN (SELECT o.user_id FROM user_privacy_zones o WHERE o.id = b.target_id)
                WHEN 'tag_zone' THEN (SELECT t.user_id FROM tag_zones o JOIN tags t ON t.id = o.tag_id WHERE o.id = b.target_id)
            END, false) AS bound_by_owner
        FROM governance_scope_target_bindings b
        JOIN governance_scopes s ON s.id = b.scope_id
        JOIN governance_actor_roles r ON r.scope_id = b.scope_id
        CROSS JOIN LATERAL unnest(r.permissions) AS p(permission)
        CROSS JOIN LATERAL (SELECT COALESCE(r.created_by = COALESCE(s.owner_user_id, s.created_by), false) AS owns_scope) author
        LEFT JOIN LATERAL (
            SELECT count(*) > 0 AS held,
                    CASE WHEN bool_or(o.valid_until IS NULL) THEN NULL ELSE max(o.valid_until) END AS valid_until
            FROM governance_actor_roles o
            WHERE o.scope_id = s.id
                AND o.actor_type = 'user'
                AND o.actor_user_id = r.created_by
                AND o.created_by = COALESCE(s.owner_user_id, s.created_by)
                AND 'manage_roles' = ANY(o.permissions)
                AND o.created_at <= r.created_at
                AND o.revoked_at IS NULL AND (o.valid_from IS NULL OR o.valid_from <= NOW())
                AND (o.valid_until IS NULL OR o.valid_until > NOW())
        ) may_grant ON NOT author.owns_scope
        LEFT JOIN LATERAL (
            SELECT count(*) > 0 AS held,
                    CASE WHEN bool_or(o.valid_until IS NULL) THEN NULL ELSE max(o.valid_until) END AS valid_until
            FROM governance_actor_roles o
            WHERE o.scope_id = s.id
                AND o.actor_type = 'user'
                AND o.actor_user_id = r.created_by
                AND o.created_by = COALESCE(s.owner_user_id, s.created_by)
                AND p.permission = ANY(o.permissions)
                AND o.created_at <= r.created_at
                AND o.revoked_at IS NULL AND (o.valid_from IS NULL OR o.valid_from <= NOW())
                AND (o.valid_until IS NULL OR o.valid_until > NOW())
        ) given ON NOT author.owns_scope
        WHERE b.target_kind = t.target_kind
            AND b.target_id = t.target_id
            AND (author.owns_scope OR (p.permission <> 'manage_roles' AND may_grant.held AND given.held))
            AND r.actor_type IN ('user', 'group', 'system')
            AND r.revoked_at IS NULL AND (r.valid_from IS NULL OR r.valid_from <= NOW())
            AND (r.valid_until IS NULL OR r.valid_until > NOW())
            AND b.revoked_at IS NULL AND (b.valid_from IS NULL OR b.valid_from <= NOW())
            AND (b.valid_until IS NULL OR b.valid_until > NOW())
            AND s.archived_at IS NULL AND (s.valid_from IS NULL OR s.valid_from <= NOW())
            AND (s.valid_until IS NULL OR s.valid_until > NOW())
    ),
    authority AS (
        SELECT g.actor_user_id AS user_id, g.permission,
                GREATEST(g.granted_at, g.bound_at) AS since,
                CASE WHEN bool_or(g.valid_until IS NULL) THEN NULL ELSE max(g.valid_until) END AS valid_until
        FROM grants g
        WHERE g.bound_by_owner
            AND g.granted_by_owner
            AND g.actor_type = 'user'
            AND (
            g.permissions_scope = 'full'
                OR (g.permission = 'edit_metadata' AND g.permissions_scope = 'metadata')
                OR (g.permission = 'link_external_refs' AND g.permissions_scope = 'metadata')
                OR (g.permission = 'edit_geometry' AND g.permissions_scope = 'geometry')
                OR (g.permission = 'manage_reports' AND g.permissions_scope = 'reports')
                OR (g.permission = 'manage_events' AND g.permissions_scope = 'events')
                OR (g.permission = 'manage_members' AND g.permissions_scope = 'membership')
                OR (g.permission IN ('hide_or_archive', 'disable_leaderboard', 'disable_gps_download', 'resolve_claims') AND g.permissions_scope = 'moderation')
        )
        GROUP BY g.actor_user_id, g.permission, GREATEST(g.granted_at, g.bound_at)
    ),
    held AS (
        SELECT author.bound_by, author.bound_at, a.permission,
                CASE WHEN bool_or(a.valid_until IS NULL) THEN NULL ELSE max(a.valid_until) END AS valid_until
        FROM (SELECT DISTINCT g.bound_by, g.bound_at FROM grants g WHERE NOT g.bound_by_owner) author
        JOIN authority a ON a.user_id = author.bound_by
            AND a.since <= author.bound_at
        GROUP BY author.bound_by, author.bound_at, a.permission
    ),
    manager_grants AS (
        SELECT g.actor_type, g.actor_user_id, g.actor_ref, g.scope_id,
                g.target_kind, g.target_id, g.permissions_scope, g.permission, g.valid_from,
                LEAST(g.valid_until, may_bind.valid_until, holds.valid_until) AS valid_until
        FROM grants g
        JOIN held may_bind ON may_bind.bound_by = g.bound_by
            AND may_bind.bound_at = g.bound_at
            AND may_bind.permission = 'manage_roles'
        JOIN held holds ON holds.bound_by = g.bound_by
            AND holds.bound_at = g.bound_at
            AND holds.permission = g.permission
        WHERE NOT g.bound_by_owner
            AND g.permission <> 'manage_roles'
    )
    SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id,
            array_agg(permission ORDER BY permission) AS permissions, permissions_scope,
            max(valid_from) AS valid_from, min(valid_until) AS valid_until
    FROM (
        SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope, permission,
                CASE WHEN bool_or(valid_from IS NULL) THEN NULL ELSE min(valid_from) END AS valid_from,
                CASE WHEN bool_or(valid_until IS NULL) THEN NULL ELSE max(valid_until) END AS valid_until
        FROM (
            SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope, permission, valid_from, valid_until FROM grants WHERE bound_by_owner
            UNION ALL
            SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope, permission, valid_from, valid_until FROM manager_grants
        ) granted
        GROUP BY actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope, permission
    ) by_permission
    GROUP BY actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope
) rights;
