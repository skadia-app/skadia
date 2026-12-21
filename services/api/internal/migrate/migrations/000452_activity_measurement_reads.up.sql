DO $preflight$
DECLARE
    streams CONSTANT regclass := 'public.activity_streams'::regclass;
    definitions CONSTANT regclass := 'public.developer_field_definitions'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    stream_owner CONSTANT name := public.skadia_db_role('skadia_stream');
    request_oid oid;
    stream_oid oid;
BEGIN
    LOCK TABLE ONLY public.activity_streams IN ACCESS SHARE MODE;

    IF EXISTS (
        SELECT FROM pg_catalog.pg_class AS c
        WHERE c.oid = streams AND (c.relrowsecurity OR c.relforcerowsecurity OR EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p WHERE p.polrelid = streams
        ))
    ) THEN
        RAISE EXCEPTION 'Cannot install activity measurement reads: activity_streams has row-level security or row-level policies'
            USING ERRCODE = '0A000';
    END IF;

    SELECT r.oid INTO stream_oid
    FROM pg_catalog.pg_roles AS r
    JOIN pg_catalog.pg_class AS v ON v.relowner = r.oid
    WHERE r.rolname = stream_owner
      AND v.oid = pg_catalog.to_regclass('public.skadia_activity_detail_stream')
      AND pg_catalog.shobj_description(r.oid, 'pg_authid') = 'Skadia database role for ' || current_database()
      AND NOT (r.rolcanlogin OR r.rolinherit OR r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls);
    IF stream_oid IS NULL OR NOT pg_catalog.has_table_privilege(stream_oid, streams, 'SELECT') THEN
        RAISE EXCEPTION 'Cannot install activity measurement reads: missing isolated detail stream owner'
            USING ERRCODE = '0A000';
    END IF;

    SELECT r.oid INTO request_oid
    FROM pg_catalog.pg_roles AS r WHERE r.rolname = request_role
      AND NOT (r.rolcanlogin OR r.rolsuper OR r.rolbypassrls);

    -- Check the effective Request role, not membership of unrelated cluster roles.
    IF request_oid IS NULL OR pg_catalog.pg_has_role(request_oid, stream_oid, 'USAGE')
       OR pg_catalog.pg_has_role(request_oid, stream_oid, 'SET')
       OR EXISTS (
           SELECT FROM pg_catalog.pg_class AS c
           WHERE c.oid IN ('public.activities'::regclass, 'public.activity_fusion_memberships'::regclass)
             AND (NOT c.relrowsecurity OR pg_catalog.pg_has_role(request_oid, c.relowner, 'USAGE'))
       )
       OR pg_catalog.has_any_column_privilege(request_oid, streams, 'SELECT,INSERT,UPDATE,REFERENCES')
       OR pg_catalog.has_table_privilege(request_oid, streams, 'DELETE,TRUNCATE,TRIGGER,MAINTAIN')
       OR pg_catalog.has_any_column_privilege(request_oid, definitions, 'SELECT,INSERT,UPDATE,REFERENCES')
       OR pg_catalog.has_table_privilege(request_oid, definitions, 'DELETE,TRUNCATE,TRIGGER,MAINTAIN')
    THEN
        RAISE EXCEPTION 'Cannot install activity measurement reads: request role has incompatible rights'
            USING ERRCODE = '0A000',
                  HINT = 'Review the effective request role, activity policies and raw data grants. Existing rights were not changed.';
    END IF;
END
$preflight$;

-- Both the merge reader and the bound request use the same source rule.
-- Request still evaluates both activity policies, and its own account is an
-- explicit additional restriction even if an operator policy allows more rows.
CREATE VIEW public.skadia_activity_recording_sources
WITH (security_invoker = true, security_barrier = true) AS
SELECT a.id AS root_id, a.user_id, COALESCE(leg.id, a.id) AS source_id,
       leg.started_at AS source_started_at
FROM public.activities AS a
LEFT JOIN public.activities AS leg ON a.sport_type = 'multisport'
    AND leg.parent_id = a.id AND leg.user_id = a.user_id
    AND NOT EXISTS (
        SELECT FROM public.activity_fusion_memberships AS m WHERE m.source_id = leg.id
    )
WHERE CURRENT_USER <> public.skadia_db_role('skadia_request')
   OR a.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid;

CREATE VIEW public.skadia_activity_measurement_sources
WITH (security_invoker = true, security_barrier = true) AS
WITH binding AS MATERIALIZED (
    SELECT NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid AS user_id,
           NULLIF(pg_catalog.current_setting('skadia.activity_measurement_id', true), '')::uuid AS root_id,
           pg_catalog.current_setting('skadia.activity_measurement_mode', true) AS mode
), selected AS (
    SELECT p.id AS activity_id, p.started_at AS source_started_at, b.user_id
    FROM binding AS b
    JOIN public.activities AS p ON p.id = b.root_id AND p.user_id = b.user_id
    WHERE b.mode = 'self'
    UNION ALL
    SELECT r.source_id, r.source_started_at, b.user_id
    FROM binding AS b
    JOIN public.skadia_activity_recording_sources AS r
         ON r.root_id = b.root_id AND r.user_id = b.user_id
    WHERE b.mode = 'stored'
)
SELECT a.id AS activity_id, r.source_started_at,
       COALESCE(a.stream_time_rev = a.streams_rev, false)
           AND ((a.stream_time_min IS NULL) = (a.stream_time_max IS NULL)) AS stream_time_valid,
       a.stream_time_min, a.stream_time_max
FROM selected AS r
JOIN public.activities AS a ON a.id = r.activity_id AND a.user_id = r.user_id;

-- Reuse the detail stream owner's existing read rights, without expanding
-- the privileges on the hypertable or exposing newly added stream columns.
CREATE VIEW public.skadia_activity_measurement_stream
WITH (security_invoker = false, security_barrier = true) AS
SELECT
    s.time, s.activity_id, s.lat, s.lng, s.altitude_m, s.speed_ms, s.distance_m, s.heart_rate,
    s.power_w, s.cadence, s.temperature_c, s.ground_contact_time_ms, s.vertical_oscillation_mm,
    s.stance_time_percent, s.left_right_balance, s.grade_pct, s.vertical_speed_ms,
    s.gps_accuracy_m, s.calories, s.resistance, s.total_cycles, s.accumulated_power_w,
    s.absolute_pressure_pa, s.ascent_rate_ms, s.time_from_course_s, s.activity_type,
    s.device_index, s.step_length_mm, s.vertical_ratio_pct, s.stance_time_balance_pct,
    s.cycle_length_m, s.fractional_cadence, s.left_torque_effectiveness_pct,
    s.right_torque_effectiveness_pct, s.left_pedal_smoothness_pct,
    s.right_pedal_smoothness_pct, s.combined_pedal_smoothness_pct, s.left_pco_mm,
    s.right_pco_mm, s.left_power_phase_start_deg, s.left_power_phase_end_deg,
    s.left_power_phase_peak_start_deg, s.left_power_phase_peak_end_deg,
    s.right_power_phase_start_deg, s.right_power_phase_end_deg,
    s.right_power_phase_peak_start_deg, s.right_power_phase_peak_end_deg,
    s.total_hemoglobin_conc, s.total_hemoglobin_conc_min, s.total_hemoglobin_conc_max,
    s.saturated_hemoglobin_pct, s.saturated_hemoglobin_pct_min, s.saturated_hemoglobin_pct_max,
    s.motor_power_w, s.ebike_travel_range_km, s.ebike_battery_level_pct, s.ebike_assist_mode,
    s.ebike_assist_level_pct, s.core_temperature_c, s.enhanced_respiration_rate,
    s.current_stress, s.battery_soc_pct, s.grit, s.flow, s.stroke_type, s.zone,
    s.ball_speed_ms, s.depth_m, s.next_stop_depth_m, s.next_stop_time_s, s.time_to_surface_s,
    s.ndl_time_s, s.cns_load_pct, s.n2_load_pct, s.air_time_remaining_s, s.pressure_sac,
    s.volume_sac, s.rmv, s.po2, s.developer_fields, s.heading, s.potential_stamina, s.stamina,
    s.gap_speed_ms, s.radar_vehicle_count, s.radar_nearest_range_m, s.radar_total_count,
    s.running_smoothness_pct, s.glucose_mg_dl, s.respiration_rate, s.stress_level
FROM public.skadia_activity_measurement_sources AS src
JOIN public.activity_streams AS s ON s.activity_id = src.activity_id;

-- Only the isolated projection owner can use this fixed catalog surface.
-- Request reads the final key-matched result below, not the catalog itself.
CREATE VIEW public.skadia_activity_measurement_field_catalog
WITH (security_invoker = false, security_barrier = true) AS
SELECT field_name, units, application_id, developer_data_index, field_definition_number
FROM public.developer_field_definitions;

CREATE VIEW public.skadia_activity_measurement_fields
WITH (security_invoker = false, security_barrier = true) AS
WITH source_range AS MATERIALIZED (
    SELECT activity_id, stream_time_valid, stream_time_min, stream_time_max
    FROM public.skadia_activity_measurement_sources
    WHERE pg_catalog.current_setting('skadia.activity_measurement_mode', true) = 'self'
), field_rows AS MATERIALIZED (
    -- In one snapshot, a valid stored range includes all rows; an invalid
    -- range keeps the ID filter only. A valid empty range reads no rows.
    SELECT sample.developer_fields
    FROM (
        SELECT s.time, s.developer_fields
        FROM public.skadia_activity_measurement_stream AS s
        WHERE (SELECT stream_time_valid FROM source_range)
          AND s.activity_id = (SELECT activity_id FROM source_range)
          AND s.time >= (SELECT stream_time_min FROM source_range)
          AND s.time <= (SELECT stream_time_max FROM source_range)
          AND s.developer_fields IS NOT NULL
        UNION ALL
        SELECT s.time, s.developer_fields
        FROM public.skadia_activity_measurement_stream AS s
        WHERE (SELECT NOT stream_time_valid FROM source_range)
          AND s.activity_id = (SELECT activity_id FROM source_range)
          AND s.developer_fields IS NOT NULL
    ) AS sample
    ORDER BY sample.time
    LIMIT 5000
), key_names AS (
    -- Match model.DeveloperFieldsFormatKey; the stored marker is not a field.
    SELECT DISTINCT pg_catalog.jsonb_object_keys(developer_fields - '_skadia_format'::text) AS field_key
    FROM field_rows
), normalized_keys AS (
    -- Only normalize the lookup key. Keep the original JSON key in the response.
    SELECT field_key, CASE WHEN field_key <> ''
        THEN COALESCE(NULLIF(pg_catalog.ltrim(field_key, '0'), ''), '0')
    END AS digits
    FROM key_names
), stream_keys AS (
    -- Five decimal digits fit in integer. Narrow only in the smallint domain.
    SELECT field_key, CASE WHEN digits COLLATE pg_catalog."C" ~ '^[0-9]{1,5}$' THEN
        CASE WHEN digits::integer <= 32767 THEN digits::smallint END
    END AS field_number
    FROM normalized_keys
), best_app AS (
    SELECT d.application_id, d.developer_data_index
    FROM stream_keys AS k
    JOIN public.skadia_activity_measurement_field_catalog AS d
        ON d.field_definition_number = k.field_number
        AND d.application_id IS NOT NULL
    GROUP BY d.application_id, d.developer_data_index
    ORDER BY count(*) DESC
    LIMIT 1
)
SELECT DISTINCT ON (k.field_key)
       k.field_key, COALESCE(d.field_name, k.field_key) AS field_name,
       COALESCE(d.units, '') AS units, COALESCE(pg_catalog.encode(d.application_id, 'hex'), '') AS app_id
FROM stream_keys AS k
LEFT JOIN public.skadia_activity_measurement_field_catalog AS d ON (
    d.field_name = k.field_key OR (
        d.field_definition_number = k.field_number
        AND d.application_id IS NOT NULL
        AND EXISTS (
            SELECT FROM best_app AS b
            WHERE b.application_id = d.application_id AND b.developer_data_index = d.developer_data_index
        )
    )
)
ORDER BY k.field_key, d.units DESC NULLS LAST;

DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    stream_owner CONSTANT name := public.skadia_db_role('skadia_stream');
    temporary_schema_create boolean := NOT pg_catalog.has_schema_privilege(stream_owner, 'public', 'CREATE');
    temporary_set boolean := NOT pg_catalog.pg_has_role(CURRENT_USER, stream_owner, 'SET');
    existing_membership boolean;
    grantee record;
BEGIN
    REVOKE ALL ON TABLE public.skadia_activity_recording_sources, public.skadia_activity_measurement_sources,
        public.skadia_activity_measurement_stream, public.skadia_activity_measurement_field_catalog,
        public.skadia_activity_measurement_fields FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT c.relname, r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE c.oid IN ('public.skadia_activity_recording_sources'::regclass,
                        'public.skadia_activity_measurement_sources'::regclass,
                        'public.skadia_activity_measurement_stream'::regclass,
                        'public.skadia_activity_measurement_field_catalog'::regclass,
                        'public.skadia_activity_measurement_fields'::regclass)
          AND a.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.%I FROM %I CASCADE', grantee.relname, grantee.rolname);
    END LOOP;

    EXECUTE pg_catalog.format(
        'GRANT SELECT ON TABLE public.skadia_activity_recording_sources, public.skadia_activity_measurement_sources,
         public.skadia_activity_measurement_stream, public.skadia_activity_measurement_fields TO %I', request_role);
    EXECUTE pg_catalog.format(
        'GRANT SELECT ON TABLE public.skadia_activity_measurement_sources, public.skadia_activity_measurement_field_catalog TO %I',
        stream_owner);

    -- Superusers need no transient grant. Preserve any pre-existing direct
    -- grant and its unrelated options when a migration login is not superuser.
    IF NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = CURRENT_USER) THEN
        IF temporary_schema_create THEN
            EXECUTE pg_catalog.format('GRANT CREATE ON SCHEMA public TO %I', stream_owner);
        END IF;
        IF temporary_set THEN
            SELECT EXISTS (
                SELECT FROM pg_catalog.pg_auth_members
                WHERE roleid = stream_owner::regrole AND member = CURRENT_USER::regrole AND grantor = CURRENT_USER::regrole
            ) INTO existing_membership;
            IF existing_membership THEN
                EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH SET TRUE GRANTED BY CURRENT_USER', stream_owner);
            ELSE
                EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH INHERIT FALSE, SET TRUE GRANTED BY CURRENT_USER', stream_owner);
            END IF;
        END IF;
    ELSE
        temporary_schema_create := false;
        temporary_set := false;
    END IF;

    EXECUTE pg_catalog.format('ALTER VIEW public.skadia_activity_measurement_stream OWNER TO %I', stream_owner);
    EXECUTE pg_catalog.format('ALTER VIEW public.skadia_activity_measurement_fields OWNER TO %I', stream_owner);

    IF temporary_set THEN
        IF existing_membership THEN
            EXECUTE pg_catalog.format('REVOKE SET OPTION FOR %I FROM CURRENT_USER GRANTED BY CURRENT_USER', stream_owner);
        ELSE
            EXECUTE pg_catalog.format('REVOKE %I FROM CURRENT_USER GRANTED BY CURRENT_USER', stream_owner);
        END IF;
    END IF;
    IF temporary_schema_create THEN
        EXECUTE pg_catalog.format('REVOKE CREATE ON SCHEMA public FROM %I', stream_owner);
    END IF;
END
$install$;
