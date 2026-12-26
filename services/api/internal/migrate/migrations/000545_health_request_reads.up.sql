-- Let the request role read the health columns that an account's own health
-- responses use. Rules and grants of other roles stay as they are; a starting
-- state that cannot be kept intact is refused.
DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    managed_names CONSTANT name[] := ARRAY['request_health_account', 'request_health_read'];
    marker CONSTANT text := 'Skadia health request reads v1: ';
    hrv CONSTANT regprocedure := 'public.health_hrv_days(uuid,date,date,text,timestamptz)'::regprocedure;
    -- These tables get row security here. The reader roles have had it on
    -- the other six.
    unprotected CONSTANT name[] := ARRAY['health_training_load', 'health_stress_snapshots',
        'health_spo2_snapshots', 'health_blood_pressure', 'health_fitness_age'];
    columns_by_table CONSTANT jsonb := '{
        "health_blood_pressure": [
            "user_id", "measured_at_utc", "systolic", "diastolic", "pulse", "source_type", "extra_data",
            "created_at", "metric_meta"
        ],
        "health_daily_summary": [
            "user_id", "calendar_date", "total_steps", "step_goal", "total_distance_m", "active_seconds",
            "highly_active_seconds", "resting_heart_rate", "metric_meta", "resting_heart_rate_7d_avg",
            "min_heart_rate", "max_heart_rate", "total_calories", "active_calories", "bmr_calories", "stress_avg",
            "body_battery_min", "body_battery_max", "hydration_ml", "hydration_goal_ml", "source_type",
            "extra_data", "created_at"
        ],
        "health_fitness_age": [
            "user_id", "calendar_date", "fitness_age", "source_type", "extra_data", "created_at"
        ],
        "health_hrv_night_values": [
            "user_id", "ts", "rmssd_ms", "source_type", "calendar_date"
        ],
        "health_readiness_scores": [
            "user_id", "calendar_date", "score", "level", "sleep_score", "hrv_weekly_avg_ms", "recovery_time_min",
            "acwr_pct", "hrv_factor_pct", "sleep_history_factor_pct", "stress_history_factor_pct",
            "recovery_time_factor_pct", "source_type", "extra_data", "created_at"
        ],
        "health_sleep": [
            "user_id", "calendar_date", "sleep_start_utc", "sleep_end_utc", "deep_seconds", "light_seconds",
            "rem_seconds", "awake_seconds", "score_overall", "score_quality", "score_duration", "score_deep",
            "score_rem", "respiration_avg", "awake_count", "restless_moments", "avg_sleep_stress", "source_type",
            "extra_data", "score_light", "score_awake_time", "score_awakenings", "score_combined_awake",
            "score_restlessness", "score_interruptions", "score_recovery", "created_at"
        ],
        "health_snapshots": [
            "user_id", "measured_at_utc", "rmssd_ms", "sdrr_ms", "avg_heart_rate_bpm", "spo2_pct",
            "respiration_brpm", "stress_level", "title", "time_of_day", "source_type", "extra_data", "created_at",
            "metric_meta"
        ],
        "health_spo2_snapshots": [
            "user_id", "measured_at_utc", "spo2_pct", "source_type", "extra_data", "confidence", "created_at",
            "metric_meta"
        ],
        "health_stress_snapshots": [
            "user_id", "measured_at_utc", "stress_level", "source_type", "extra_data", "created_at", "metric_meta"
        ],
        "health_training_load": [
            "user_id", "calendar_date", "atl_acute", "ctl_chronic", "acwr_pct", "acwr_status", "source_type",
            "extra_data", "created_at"
        ],
        "health_weight_entries": [
            "user_id", "measured_at_utc", "weight_g", "bmi", "body_fat_pct", "muscle_mass_g", "bone_mass_g",
            "source_type", "extra_data", "percent_hydration", "visceral_fat_mass_g", "basal_met", "active_met",
            "physique_rating", "metabolic_age", "visceral_fat_rating", "subcutaneous_fat_pct", "protein_pct",
            "skeletal_muscle_pct", "lean_body_mass_g", "total_body_water_l", "created_at", "metric_meta"
        ]
    }';
    request_oid oid;
    table_name name;
    target regclass;
    enable_here boolean;
    baseline pg_catalog.pg_class%ROWTYPE;
    read_columns name[];
    col name;
    chunk regclass;
    policy_shape jsonb;
    owned_acl jsonb;
    all_acl jsonb;
    receipt jsonb;
    blocker name;
    via_public boolean;
BEGIN
    -- The rules need every one of these tables exclusively. Each wait for a
    -- lock ends before the server looks for deadlocks (deadlock_timeout, one
    -- second by default), so that it is usually not another transaction that
    -- fails. The runner starts again after a wait that ran out.
    PERFORM pg_catalog.set_config('lock_timeout', '500ms', true);
    LOCK TABLE ONLY public.health_blood_pressure, ONLY public.health_daily_summary,
        ONLY public.health_fitness_age, ONLY public.health_hrv_night_values,
        ONLY public.health_readiness_scores, ONLY public.health_sleep, ONLY public.health_snapshots,
        ONLY public.health_spo2_snapshots, ONLY public.health_stress_snapshots,
        ONLY public.health_training_load, ONLY public.health_weight_entries IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot scope health reads: incompatible request role'
            USING HINT = 'The request role must exist without LOGIN, SUPERUSER and BYPASSRLS. '
                'Restore that before upgrading; nothing was changed.';
    END IF;
    -- The HRV day function takes the account as an argument. It may only read
    -- with the rights and under the row security of its caller.
    IF (SELECT pg_catalog.pg_has_role(request_oid, p.proowner, 'USAGE')
        FROM pg_catalog.pg_proc AS p WHERE p.oid = hrv) THEN
        RAISE EXCEPTION 'Cannot scope health reads: request role has owner rights on %', hrv
            USING HINT = 'Remove the request role from the owner of this function before upgrading; '
                'nothing was changed.';
    END IF;
    IF (SELECT p.prosecdef FROM pg_catalog.pg_proc AS p WHERE p.oid = hrv) THEN
        RAISE EXCEPTION 'Cannot scope health reads: % does not read with the rights of its caller', hrv
            USING HINT = 'Review this function before upgrading; nothing was changed.';
    END IF;
    IF pg_catalog.has_function_privilege(request_oid, hrv, 'EXECUTE') THEN
        SELECT EXISTS (
            SELECT FROM pg_catalog.pg_proc AS p
            CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(p.proacl, pg_catalog.acldefault('f', p.proowner))) AS a
            WHERE p.oid = hrv AND a.grantee = 0
        ) INTO via_public;
        RAISE EXCEPTION 'Cannot scope health reads: existing request grant on %', hrv
            USING HINT = CASE WHEN via_public
                THEN 'EXECUTE on this function is granted to PUBLIC and so reaches the request role. '
                    'Revoke it from PUBLIC before upgrading; nothing was changed.'
                ELSE 'Revoke the EXECUTE grant that reaches the request role before upgrading; '
                    'nothing was changed.' END;
    END IF;

    FOR table_name IN
        SELECT k FROM pg_catalog.jsonb_object_keys(columns_by_table) AS k ORDER BY k
    LOOP
        target := pg_catalog.format('public.%I', table_name)::regclass;
        enable_here := table_name = ANY(unprotected);
        SELECT pg_catalog.array_agg(c::name) INTO read_columns
        FROM pg_catalog.jsonb_array_elements_text(columns_by_table -> table_name::text) AS c;
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        IF pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot scope health reads: request role has owner rights on %', target
                USING HINT = 'Remove the request role from the owner of this table before upgrading; '
                    'nothing was changed.';
        END IF;
        IF (SELECT count(*) FROM pg_catalog.pg_attribute
            WHERE attrelid = target AND attnum > 0 AND NOT attisdropped AND attname = ANY(read_columns))
           <> pg_catalog.cardinality(read_columns) THEN
            RAISE EXCEPTION 'Cannot scope health reads: columns changed on %', target
                USING HINT = 'A health column of this version is missing. Restore the renamed or dropped '
                    'column before upgrading; nothing was changed.';
        END IF;
        IF EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = baseline.relname) OR
           EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
            RAISE EXCEPTION 'Cannot scope health reads: conflicting rollback state or policy name on %', target
                USING HINT = 'Remove the row for this table from skadia_previous_request_rls and rename a policy '
                    'called request_health_account or request_health_read before upgrading; nothing was changed.';
        END IF;
        IF baseline.relforcerowsecurity OR baseline.relrowsecurity = enable_here THEN
            RAISE EXCEPTION 'Cannot scope health reads: unexpected row security state on %', target
                USING HINT = 'Keep the existing protections in place. Review this table''s row security '
                    'configuration and obtain a supported upgrade plan before retrying; nothing was changed.';
        END IF;
        -- Enabling row security must not activate dormant policies or take
        -- rows away from another role that reads or writes them directly. A
        -- role that bypasses row security loses nothing, and a privilege
        -- that reaches no rows does not count.
        SELECT EXISTS (
            SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND 0 = ANY(polroles)
        ) OR EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = 0
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = 0
        ) INTO via_public;
        IF enable_here AND (
            EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target) OR
            EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a
                WHERE a.grantee <> baseline.relowner
                  AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
                  AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles AS r
                                  WHERE r.oid = a.grantee AND (r.rolsuper OR r.rolbypassrls))
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
                  AND a.grantee <> baseline.relowner
                  AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
                  AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles AS r
                                  WHERE r.oid = a.grantee AND (r.rolsuper OR r.rolbypassrls))
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope health reads: existing policies or grants for other roles on %', target
                USING HINT = 'This table gets row security here, which would take its rows away from those roles'
                    || CASE WHEN via_public THEN ' (PUBLIC is among them)' ELSE '' END
                    || '. Review its policies and grants before upgrading; nothing was changed.';
        END IF;
        -- The schema's own policies on these tables are for other roles:
        -- user_isolation_direct for the reader role on the daily summary,
        -- sleep, snapshots, weight entries, readiness scores and HRV night
        -- values, and sql_agent_isolation with sql_agent_area_health for the
        -- assistant role on the first four of them. None of them applies to
        -- the request role, so no policy is expected to reach it on any of
        -- the eleven tables. Any policy that does is an operator's own. A new permissive policy
        -- would be ORed into it, whether it allows or denies.
        SELECT p.polname, 0 = ANY(p.polroles) INTO blocker, via_public
        FROM pg_catalog.pg_policy AS p
        WHERE p.polrelid = target AND EXISTS (
            SELECT FROM unnest(p.polroles) AS applies(role_oid)
            WHERE CASE WHEN applies.role_oid = 0 THEN true
                       ELSE pg_catalog.pg_has_role(request_oid, applies.role_oid, 'USAGE') END
        )
        ORDER BY p.polname LIMIT 1;
        IF FOUND THEN
            RAISE EXCEPTION 'Cannot scope health reads: existing policy for the request role on % (%)',
                target, blocker
                USING HINT = CASE WHEN via_public
                    THEN 'This policy is for PUBLIC and so applies to the request role. Limit it to the roles '
                        'that need it before upgrading; nothing was changed.'
                    ELSE 'This policy applies to the request role, directly or through a role it inherits. '
                        'Remove or re-target it before upgrading; nothing was changed.' END;
        END IF;
        IF pg_catalog.has_any_column_privilege(request_oid, target, 'SELECT, INSERT, UPDATE, REFERENCES') OR
           pg_catalog.has_table_privilege(request_oid, target, 'DELETE, TRUNCATE, TRIGGER') OR EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = request_oid
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = request_oid
        ) THEN
            SELECT EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = 0
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = 0
            ) INTO via_public;
            RAISE EXCEPTION 'Cannot scope health reads: existing request grant on %', target
                USING HINT = CASE WHEN via_public
                    THEN 'A grant to PUBLIC on this table reaches the request role. Revoke it from PUBLIC '
                        'before upgrading; nothing was changed.'
                    ELSE 'Revoke the grants on this table that reach the request role, directly or through '
                        'a role it inherits, before upgrading; nothing was changed.' END;
        END IF;
        -- A role that inherits the request role would have its own reads
        -- filtered by the restrictive account policy.
        IF EXISTS (
            SELECT FROM pg_catalog.pg_roles AS r
            WHERE r.oid NOT IN (request_oid, baseline.relowner) AND NOT (r.rolsuper OR r.rolbypassrls)
              AND pg_catalog.pg_has_role(r.oid, request_oid, 'USAGE')
              AND EXISTS (
                  SELECT FROM pg_catalog.pg_policy AS p
                  WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('r', '*')
                    AND EXISTS (
                        SELECT FROM unnest(p.polroles) AS applies(role_oid)
                        WHERE CASE WHEN applies.role_oid = 0 THEN true
                                   ELSE pg_catalog.pg_has_role(r.oid, applies.role_oid, 'USAGE') END
                    )
              )
        ) THEN
            RAISE EXCEPTION 'Cannot scope health reads: a role with a read policy on % inherits the request role', target
                USING HINT = 'Separate that role from the request role before upgrading; nothing was changed.';
        END IF;

        IF enable_here THEN
            INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
            VALUES (baseline.relname, false);
        END IF;
        EXECUTE pg_catalog.format(
            'CREATE POLICY request_health_account ON %s AS RESTRICTIVE FOR SELECT TO %I USING (
                 user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
             )', target, request_role);
        EXECUTE pg_catalog.format(
            'CREATE POLICY request_health_read ON %s FOR SELECT TO %I USING (true)', target, request_role);
        FOREACH col IN ARRAY read_columns LOOP
            EXECUTE pg_catalog.format('GRANT SELECT (%I) ON %s TO %I', col, target, request_role);
        END LOOP;
        -- The read access is granted on the table itself, not on its time
        -- partitions.
        FOR chunk IN
            SELECT i.inhrelid::regclass FROM pg_catalog.pg_inherits AS i
            WHERE i.inhparent = target ORDER BY i.inhrelid
        LOOP
            EXECUTE pg_catalog.format('REVOKE ALL ON TABLE %s FROM %I', chunk, request_role);
            IF pg_catalog.has_any_column_privilege(request_oid, chunk, 'SELECT, INSERT, UPDATE, REFERENCES') OR
               pg_catalog.has_table_privilege(request_oid, chunk, 'DELETE, TRUNCATE, TRIGGER') THEN
                SELECT EXISTS (
                    SELECT FROM pg_catalog.pg_class AS c
                    CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a WHERE c.oid = chunk AND a.grantee = 0
                ) OR EXISTS (
                    SELECT FROM pg_catalog.pg_attribute AS att
                    CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                    WHERE att.attrelid = chunk AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = 0
                ) INTO via_public;
                RAISE EXCEPTION 'Cannot scope health reads: existing request grant on % of %', chunk, target
                    USING HINT = CASE WHEN via_public
                        THEN 'A grant to PUBLIC on this chunk reaches the request role. Revoke it from PUBLIC '
                            'before upgrading; nothing was changed.'
                        ELSE 'Revoke the grants on this chunk that reach the request role through a role it '
                            'inherits before upgrading; nothing was changed.' END;
            END IF;
        END LOOP;
        -- FORCE stays off: the owner keeps importing, exporting and deleting.
        EXECUTE pg_catalog.format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);

        -- Deparse with a fixed search path, so the receipt does not depend on
        -- the session; the block leaves no lasting setting behind.
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                    p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
                    pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
                ) ORDER BY p.polname) INTO policy_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SKH38' USING MESSAGE = 'Restore health policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SKH38' THEN
            NULL;
        END;
        SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                att.attname, a.privilege_type, pg_catalog.pg_get_userbyid(a.grantor), a.is_grantable
            ) ORDER BY att.attname, a.privilege_type, pg_catalog.pg_get_userbyid(a.grantor)), '[]'::jsonb)
        INTO owned_acl
        FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = request_oid;
        IF pg_catalog.jsonb_array_length(owned_acl) <> pg_catalog.cardinality(read_columns) OR EXISTS (
            SELECT FROM pg_catalog.jsonb_array_elements(owned_acl) AS item
            WHERE NOT (item->>0 = ANY(read_columns::text[]))
               OR item->>1 IS DISTINCT FROM 'SELECT'
               OR item->>2 IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner)
               OR item->>3 IS DISTINCT FROM 'false'
        ) THEN
            RAISE EXCEPTION 'Cannot scope health reads: unexpected grant ownership on %', target
                USING HINT = 'Run the upgrade as the owner of the health tables or as a superuser; '
                    'nothing was changed.';
        END IF;
        -- Only a rollback that turns row security off again has to know the
        -- rights of the other roles.
        all_acl := NULL;
        IF enable_here THEN
            SELECT pg_catalog.jsonb_build_object(
                'table', COALESCE((
                    SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                        pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type, a.is_grantable
                    ) ORDER BY pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type)
                    FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) AS a
                ), '[]'::jsonb),
                'columns', COALESCE((
                    SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                        att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type, a.is_grantable
                    ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type)
                    FROM pg_catalog.pg_attribute AS att
                    CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                    WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
                ), '[]'::jsonb)
            ) INTO all_acl
            FROM pg_catalog.pg_class AS c WHERE c.oid = target;
        END IF;
        receipt := pg_catalog.jsonb_build_object(
            'version', 1, 'role', request_role, 'owner', pg_catalog.pg_get_userbyid(baseline.relowner),
            'enabled_rls', enable_here, 'policies', policy_shape, 'owned_acl', owned_acl,
            'installed_acl', all_acl
        );
        -- Names, not catalog OIDs, keep this receipt valid after dump/restore.
        EXECUTE pg_catalog.format('COMMENT ON POLICY request_health_account ON %s IS %L',
            target, marker || receipt::text);
    END LOOP;

    EXECUTE pg_catalog.format('GRANT EXECUTE ON FUNCTION %s TO %I', hrv, request_role);
    IF (
        SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
            a.privilege_type, a.grantor = p.proowner, a.is_grantable))
        FROM pg_catalog.pg_proc AS p
        CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
        WHERE p.oid = hrv AND a.grantee = request_oid
    ) IS DISTINCT FROM '[["EXECUTE", true, false]]'::jsonb THEN
        RAISE EXCEPTION 'Cannot scope health reads: unexpected grant ownership on %', hrv
            USING HINT = 'Run the upgrade as the owner of this function or as a superuser; nothing was changed.';
    END IF;
END
$install$;
