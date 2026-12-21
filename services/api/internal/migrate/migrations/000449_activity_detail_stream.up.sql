-- Refuse the unsupported configuration before changing any database object.
-- Keep the check stable until commit: policy and row-security DDL take an
-- exclusive lock on this relation. Do not lock individual hypertable chunks.
DO $preflight$
BEGIN
    LOCK TABLE ONLY public.activity_streams IN ACCESS SHARE MODE;

    IF EXISTS (
        SELECT
        FROM pg_catalog.pg_class AS c
        WHERE c.oid = 'public.activity_streams'::pg_catalog.regclass
          AND (c.relrowsecurity OR c.relforcerowsecurity OR EXISTS (
              SELECT
              FROM pg_catalog.pg_policy AS p
              WHERE p.polrelid = c.oid
          ))
    ) THEN
        RAISE EXCEPTION 'Cannot install activity detail stream: activity_streams has row-level security or row-level policies'
            USING ERRCODE = '0A000',
                  HINT = 'Direct activity_streams policies are unsupported by this migration. Keep the existing rules intact and review the configuration before upgrading.';
    END IF;
END
$preflight$;

-- Evaluate the existing activity policies and permissions as the request role,
-- not as the owner of the stream projection.
CREATE VIEW public.skadia_activity_detail_parent
WITH (security_invoker = true, security_barrier = true) AS
WITH bound_activity AS MATERIALIZED (
    SELECT NULLIF(pg_catalog.current_setting('skadia.activity_detail_id', true), '')::uuid AS id
)
SELECT a.id, a.started_at, a.ended_at
FROM public.activities AS a
JOIN bound_activity AS b ON a.id = b.id
WHERE a.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid;

-- The inner view enforces caller visibility. Keep the join and inclusive
-- parent window even when a caller supplies additional time restrictions.
CREATE VIEW public.skadia_activity_detail_stream
WITH (security_invoker = false, security_barrier = true) AS
-- List every current stream column explicitly. A later source-table column
-- must not become visible without an explicit review.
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
FROM public.skadia_activity_detail_parent AS a
JOIN public.activity_streams AS s ON s.activity_id = a.id
WHERE s.time >= a.started_at
  AND (a.ended_at IS NULL OR s.time <= a.ended_at)
  -- This redundant predicate restricts compressed batches before expansion.
  -- Use the same activity binding, never a separate source of authority.
  AND s.activity_id = CASE
      WHEN pg_catalog.current_setting('skadia.activity_detail_id', true) <> ''
      THEN pg_catalog.current_setting('skadia.activity_detail_id', true)::uuid
      ELSE NULL::uuid
  END;

DO $install$
DECLARE
    request_role name := public.skadia_db_role('skadia_request');
    stream_owner name := public.skadia_db_role('skadia_stream');
    migration_is_superuser boolean := (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user);
    grantee record;
BEGIN
    -- These are the only new views. Remove grants copied from installation
    -- defaults without changing the defaults or any existing object.
    REVOKE ALL ON TABLE public.skadia_activity_detail_parent, public.skadia_activity_detail_stream FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT c.relname, r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE c.oid IN (
            'public.skadia_activity_detail_parent'::regclass,
            'public.skadia_activity_detail_stream'::regclass
        )
          AND a.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.%I FROM %I CASCADE', grantee.relname, grantee.rolname);
    END LOOP;

    -- Refuse to adopt a same-named role from a different installation.
    EXECUTE pg_catalog.format('CREATE ROLE %I NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', stream_owner);
    EXECUTE pg_catalog.format('COMMENT ON ROLE %I IS %L', stream_owner, 'Skadia database role for ' || current_database());
    EXECUTE pg_catalog.format('GRANT USAGE ON SCHEMA public TO %I', stream_owner);
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_detail_parent TO %I', stream_owner);
    -- TimescaleDB propagates table grants to compression storage, whose
    -- columns do not match the logical hypertable. Only the isolated
    -- view owner receives this grant; the view lists its columns explicitly.
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.activity_streams TO %I', stream_owner);
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_detail_stream TO %I', request_role);

    -- A non-superuser role creator has ADMIN but not SET by default.
    -- Enable only the migration transaction to transfer this one view.
    IF NOT migration_is_superuser THEN
        EXECUTE pg_catalog.format('GRANT CREATE ON SCHEMA public TO %I', stream_owner);
        EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH INHERIT FALSE, SET TRUE GRANTED BY CURRENT_USER', stream_owner);
    END IF;
    EXECUTE pg_catalog.format('ALTER VIEW public.skadia_activity_detail_stream OWNER TO %I', stream_owner);
    IF NOT migration_is_superuser THEN
        EXECUTE pg_catalog.format('REVOKE %I FROM CURRENT_USER GRANTED BY CURRENT_USER', stream_owner);
        EXECUTE pg_catalog.format('REVOKE CREATE ON SCHEMA public FROM %I', stream_owner);
    END IF;
END
$install$;
