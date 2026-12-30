DO $$
DECLARE
    original text := pg_get_functiondef('skadia_rules.account_table_rights(skadia_rules.class)'::regprocedure);
    revised text; item record;
    issues text := pg_get_viewdef('skadia_rules.registration_issues'::regclass);
    tail int := length(issues) - length('UNION ALL') - position(reverse('UNION ALL') IN reverse(issues)) + 1;
BEGIN
    revised := original;
    FOR item IN SELECT * FROM (VALUES
        ($q$IF actor.id='account' AND r.kind<>'catalog' AND r.predicates->>'write' IS DISTINCT FROM 'false' THEN$q$,
         $q$IF actor.id<>'tool_ro' AND r.kind<>'catalog' AND r.predicates->>'write' IS DISTINCT FROM 'false' AND (actor.id='account' OR NOT coalesce(lim.deny_write,false)) THEN$q$),
        ($q$        IF actor.id='tool_rw' THEN
            rights := concat_ws(', ',rights,
                'INSERT ('||(SELECT string_agg(quote_ident(c),',') FROM unnest(lim.insert_columns) c)||')',
                'UPDATE ('||(SELECT string_agg(quote_ident(c),',') FROM unnest(lim.update_columns) c)||')',
                CASE WHEN lim.may_delete THEN 'DELETE' END);
        END IF;
$q$, '')
    ) AS change(old_text, new_text) LOOP
        IF position(item.old_text IN revised) = 0 THEN
            RAISE EXCEPTION 'Unexpected rights of the account roles: %', item.old_text;
        END IF;
        revised := replace(revised, item.old_text, item.new_text);
    END LOOP;
    EXECUTE revised;
    IF position('write_limit_issues' IN substr(issues, tail + 1)) = 0 OR position('write_limit_issues' IN left(issues, tail)) > 0 THEN
        RAISE EXCEPTION 'Unexpected list of registration issues';
    END IF;
    EXECUTE 'CREATE OR REPLACE VIEW skadia_rules.registration_issues AS ' || left(issues, tail);
END
$$;
DROP VIEW skadia_rules.write_limit_issues;
DELETE FROM skadia_rules.tool_limit WHERE rel IN (
    'activities', 'activity_gear_assignments', 'activity_gear_removals', 'activity_tag_removals',
    'activity_tags', 'automation_rules', 'chain_rotation_groups', 'chain_rotation_members',
    'component_assignments', 'gear', 'gear_components', 'gear_service_events', 'gear_service_intervals',
    'health_sleep', 'health_snapshots', 'health_weight_entries', 'planned_routes', 'route_tags',
    'routing_profiles', 'tag_zones', 'tags', 'workshop_accounts', 'workshop_assignment_reviews',
    'workshop_operations', 'workshop_requests');
ALTER TABLE skadia_rules.tool_limit
    DROP COLUMN insert_columns, DROP COLUMN update_columns, DROP COLUMN may_delete,
    ADD COLUMN deny_write boolean NOT NULL DEFAULT false;
UPDATE skadia_rules.tool_limit SET deny_write = true WHERE rel IN (
    'auth_codes', 'auth_audit_log', 'device_tokens', 'email_tokens', 'komoot_credentials',
    'oauth_connections', 'refresh_tokens', 'user_api_keys', 'email_outbox', 'email_rate_limits',
    'agent_accesses', 'agent_confirmations', 'agent_audit_log', 'agent_rate_limits', 'chat_write_trust',
    'api_idempotency_keys', 'users', 'object_access_grants', 'object_access_scopes', 'governance_actor_roles',
    'governance_scopes', 'governance_scope_target_bindings');
-- Every table gets its earlier rights with the next installation step, one
-- table per transaction, the same way as after the upgrade.
DELETE FROM skadia_rules.applied;
