-- One HRV value per calendar day for every reader, plus the platform's weekly
-- mean of that day. A day without either has no row. Only readings with an
-- RMSSD above zero take part. The value of the day is, in this order:
--   1. a confirmed entry, the last one written,
--   2. the night mean reported by the device, the last message,
--   3. the mean of the 5-minute values of the night,
--   4. any other single reading: morning first, then the better source, then
--      the earlier one.
-- Night values come before short readings so that the series stays comparable.
-- p_zone is the account zone, passed in so that readers need no access to
-- users. p_before keeps only readings taken before that instant and applies
-- before the choice. An entry with a date but no time counts from the start of
-- its day. The function runs with the rights of the caller.
CREATE FUNCTION health_hrv_days(p_user uuid, p_from date, p_to date, p_zone text, p_before timestamptz DEFAULT NULL)
RETURNS TABLE (
    calendar_date   date,
    rmssd_ms        double precision,
    measured_at_utc timestamptz,
    source_type     text,
    series_kind     text,
    weekly_avg_ms   double precision,
    weekly_source   text
)
LANGUAGE sql STABLE AS $$
    WITH snapshots AS MATERIALIZED (
        SELECT health_local_day(s.measured_at_utc, s.metric_meta, s.source_type, p_zone) AS day,
               s.measured_at_utc, s.rmssd_ms, lower(s.time_of_day) AS time_of_day, s.source_type AS label,
               CASE WHEN jsonb_typeof(s.extra_data->'weekly_avg_ms') = 'number'
                    THEN (s.extra_data->>'weekly_avg_ms')::double precision END AS weekly_avg_ms,
               health_field_origin(s.metric_meta, 'rmssd_ms', s.source_type) AS origin
        FROM health_snapshots s
        WHERE s.user_id = p_user
          -- A local day starts up to 14 hours before the UTC day. Another half
          -- day covers the night means that rule out leftovers below.
          AND s.measured_at_utc >= (p_from::timestamp AT TIME ZONE 'UTC') - interval '27 hours'
          AND s.measured_at_utc < ((p_to + 1)::timestamp AT TIME ZONE 'UTC') + interval '14 hours'
          AND (p_before IS NULL OR CASE WHEN health_date_only(s.measured_at_utc, s.metric_meta, s.source_type)
               THEN (s.measured_at_utc AT TIME ZONE 'UTC')::date <= (p_before AT TIME ZONE COALESCE(NULLIF(p_zone, ''), 'UTC'))::date
               ELSE s.measured_at_utc < p_before END)
    ), night_values AS (
        -- next_reported is the first night mean of the device that is at most
        -- one hour older than the value. One pass from the newest reading to
        -- the oldest finds it for all values.
        SELECT calendar_date, ts, rmssd_ms, source_type, min(reported) OVER (ORDER BY at DESC) AS next_reported
        FROM (
            SELECT n.ts - interval '1 hour' AS at, n.calendar_date, n.ts, n.rmssd_ms, n.source_type, NULL::timestamptz AS reported
            FROM health_hrv_night_values n
            WHERE n.user_id = p_user
              AND n.ts >= (p_from::timestamp AT TIME ZONE 'UTC') - interval '26 hours'
              AND n.ts < ((p_to + 1)::timestamp AT TIME ZONE 'UTC') + interval '14 hours'
              AND n.rmssd_ms > 0
              AND (p_before IS NULL OR n.ts < p_before)
            UNION ALL
            SELECT s.measured_at_utc, NULL, NULL, NULL, NULL, s.measured_at_utc
            FROM snapshots s
            WHERE s.origin->>'source' = 'garmin_fit' AND s.rmssd_ms > 0
        ) merged
    ), nights AS (
        -- Values without a day belong to the night from noon to noon.
        SELECT COALESCE(n.calendar_date, ((n.ts AT TIME ZONE COALESCE(NULLIF(p_zone, ''), 'UTC')) + interval '12 hours')::date) AS day,
               avg(n.rmssd_ms) AS rmssd_ms, max(n.ts) AS measured_at_utc, max(n.source_type) AS source
        FROM night_values n
        WHERE n.ts IS NOT NULL
          -- The end of a night that lasts past noon must not become the value
          -- of the next day if the device already reported that night.
          AND (n.calendar_date IS NOT NULL OR n.next_reported IS NULL OR n.next_reported > n.ts + interval '12 hours')
        GROUP BY 1
    ), readings AS (
        SELECT day, rmssd_ms, measured_at_utc, origin->>'source' AS source, 'snapshot' AS kind, time_of_day,
               health_source_rank('rmssd_ms', origin) AS source_rank,
               CASE WHEN health_is_confirmed('rmssd_ms', origin) THEN 1
                    WHEN origin->>'source' = 'garmin_fit' THEN 2
                    ELSE 4 END AS choice,
               (origin->>'at')::numeric AS written_at
        FROM snapshots
        WHERE rmssd_ms > 0
        UNION ALL
        SELECT day, rmssd_ms, measured_at_utc, source, 'night_avg', NULL, NULL, 3, NULL
        FROM nights
    ), day_values AS (
        SELECT DISTINCT ON (day) day, rmssd_ms, measured_at_utc, source, kind
        FROM readings
        ORDER BY day, choice,
                 CASE WHEN choice = 1 THEN written_at END DESC NULLS LAST,
                 CASE WHEN choice <= 2 THEN measured_at_utc END DESC NULLS LAST,
                 COALESCE(time_of_day = 'morning', false) DESC,
                 source_rank DESC NULLS LAST,
                 measured_at_utc
    ), reported AS (
        SELECT DISTINCT ON (day) day, weekly_avg_ms, label
        FROM snapshots
        WHERE weekly_avg_ms > 0
        ORDER BY day, measured_at_utc DESC
    ), weekly AS (
        SELECT COALESCE(r.calendar_date, s.day) AS day,
               COALESCE(r.hrv_weekly_avg_ms, s.weekly_avg_ms) AS weekly_avg_ms,
               COALESCE(r.source_type, s.label) AS source
        FROM (
            SELECT h.calendar_date, h.hrv_weekly_avg_ms, h.source_type
            FROM health_readiness_scores h
            WHERE h.user_id = p_user AND h.calendar_date BETWEEN p_from AND p_to AND h.hrv_weekly_avg_ms > 0
        ) r
        FULL JOIN reported s ON s.day = r.calendar_date
    )
    SELECT COALESCE(d.day, w.day), d.rmssd_ms, d.measured_at_utc, d.source, d.kind, w.weekly_avg_ms, w.source
    FROM day_values d
    FULL JOIN weekly w ON w.day = d.day
    WHERE COALESCE(d.day, w.day) BETWEEN p_from AND p_to
    ORDER BY 1
$$;

REVOKE EXECUTE ON FUNCTION health_hrv_days(uuid, date, date, text, timestamptz) FROM PUBLIC;

ALTER TABLE health_readiness_scores ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_hrv_night_values ENABLE ROW LEVEL SECURITY;

DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
    target text;
BEGIN
    EXECUTE format('GRANT EXECUTE ON FUNCTION health_hrv_days(uuid, date, date, text, timestamptz) TO %I', reader);
    FOREACH target IN ARRAY ARRAY['health_readiness_scores', 'health_hrv_night_values'] LOOP
        EXECUTE format('GRANT SELECT ON %I TO %I', target, reader);
        EXECUTE format($policy$
            CREATE POLICY user_isolation_direct ON %I FOR SELECT TO %I
            USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
        $policy$, target, reader);
    END LOOP;
END $$;
