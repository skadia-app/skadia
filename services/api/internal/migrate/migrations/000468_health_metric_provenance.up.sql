ALTER TABLE health_daily_summary ADD COLUMN metric_meta JSONB;
ALTER TABLE health_sleep ADD COLUMN metric_meta JSONB;
ALTER TABLE health_snapshots ADD COLUMN metric_meta JSONB;
ALTER TABLE health_weight_entries ADD COLUMN metric_meta JSONB;
ALTER TABLE health_readiness_scores ADD COLUMN metric_meta JSONB;
ALTER TABLE health_training_load ADD COLUMN metric_meta JSONB;
ALTER TABLE health_stress_snapshots ADD COLUMN metric_meta JSONB;
ALTER TABLE health_spo2_snapshots ADD COLUMN metric_meta JSONB;
ALTER TABLE health_blood_pressure ADD COLUMN metric_meta JSONB;
ALTER TABLE health_fitness_age ADD COLUMN metric_meta JSONB;

-- Day on which the recording of the night ends. Empty for rows written before
-- this column existed.
ALTER TABLE health_hrv_night_values ADD COLUMN calendar_date DATE;

-- Order of the sources of a health value. meta is the field's entry in
-- metric_meta. It differs from source_type_priority, which ranks training
-- zones: a platform export carries later corrections by the user that the
-- device file lacks. A legacy value has no recorded source of its own.
CREATE FUNCTION health_source_rank(field text, meta jsonb)
RETURNS integer LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN meta ? 'placeholder' THEN -1
        WHEN meta->>'source' = 'manual_override' THEN
            CASE WHEN meta ? 'legacy' AND field <> 'weight_g' THEN 35 ELSE 60 END
        WHEN meta->>'source' IN ('garmin','garmin_fit') AND meta ? 'legacy' THEN 35
        WHEN meta->>'source' = 'garmin' THEN CASE WHEN meta ? 'provisional' THEN 45 ELSE 55 END
        WHEN meta->>'source' = 'garmin_fit' THEN 50
        WHEN meta->>'source' = 'strava' THEN 30
        WHEN meta->>'source' = 'komoot' THEN 20
        WHEN meta->>'source' = 'manual' THEN 10
        WHEN meta->>'source' = 'mobile' THEN 5
        ELSE 0
    END
$$;

-- Whether a person has confirmed the value. No import replaces it.
CREATE FUNCTION health_is_confirmed(field text, meta jsonb)
RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT health_source_rank(field, meta) = 60
$$;

-- Origin of one value: its entry in metric_meta. A value written before
-- sources were recorded only has the label of its row and counts as legacy.
CREATE FUNCTION health_field_origin(meta jsonb, field text, label text)
RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN meta->field->>'source' IS NOT NULL THEN meta->field
        ELSE COALESCE(NULLIF(meta->field, 'null'), '{}') || jsonb_build_object('source', label, 'legacy', true) END
$$;

-- Three-way comparison of two values of one field: numbers by size,
-- timestamps by instant, everything else bytewise. NULL is the smallest.
CREATE FUNCTION compare_health_values(field text, a jsonb, b jsonb)
RETURNS integer LANGUAGE plpgsql STABLE AS $$
BEGIN
    a := NULLIF(a, 'null');
    b := NULLIF(b, 'null');
    IF a IS NULL OR b IS NULL THEN
        RETURN (a IS NOT NULL)::int - (b IS NOT NULL)::int;
    ELSIF jsonb_typeof(a) = 'number' AND jsonb_typeof(b) = 'number' THEN
        RETURN sign(a::numeric - b::numeric);
    ELSIF field LIKE '%\_utc' THEN
        RETURN sign(extract(epoch FROM (a #>> '{}')::timestamptz) - extract(epoch FROM (b #>> '{}')::timestamptz));
    END IF;
    RETURN ((a::text COLLATE "C") > (b::text COLLATE "C"))::int - ((a::text COLLATE "C") < (b::text COLLATE "C"))::int;
END;
$$;

-- Three-way comparison of two observations of one field, without the value:
-- rank, time of the reading, state of the export, position in the export.
-- A missing part is smaller than any present one.
CREATE FUNCTION compare_health_observations(field text, a jsonb, b jsonb)
RETURNS integer LANGUAGE sql STABLE AS $$
    SELECT COALESCE(
        NULLIF(sign(health_source_rank(field, a) - health_source_rank(field, b))::int, 0),
        NULLIF(compare_health_values('at', a->'at', b->'at'), 0),
        NULLIF(compare_health_values('export', a->'export', b->'export'), 0),
        NULLIF(compare_health_values('file', a->'pos'->0, b->'pos'->0), 0),
        compare_health_values('record', a->'pos'->1, b->'pos'->1))
$$;

-- The single rule for every writer of the ten tables above. For each field
-- the greatest (rank, time, export state, position, value) wins, so the
-- result does not depend on the order or repetition of imports. A new row
-- passes with an empty stored record. Fields that belong to one reading are
-- decided as a pair. An unconfirmed manual entry that would lose raises P4001.
-- incoming.metric_meta may carry an entry "all" that applies to every field.
CREATE FUNCTION merge_health_metrics(stored jsonb, incoming jsonb)
RETURNS jsonb LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    metadata jsonb := COALESCE(NULLIF(stored->'metric_meta', 'null'), '{}');
    candidate jsonb := COALESCE(NULLIF(incoming->'metric_meta', 'null'), '{}');
    old_label text := stored->>'source_type';
    src text := incoming->>'source_type';
    k text;
    second text;
    previous jsonb;
    observation jsonb;
    present boolean;
    offered boolean;
    value_order integer;
    verdict integer;
    best integer;
    label text;
    defaults jsonb := jsonb_build_object('source', src) || COALESCE(candidate->'all', '{}');
BEGIN
    -- Among entries by a person the last one written counts.
    IF src IN ('mobile','manual','manual_override') AND NOT defaults ? 'at' THEN
        defaults := defaults || jsonb_build_object('at', (extract(epoch FROM clock_timestamp()) * 1000000)::bigint);
    END IF;
    -- A BMI belongs to the weight it was recorded with.
    IF stored->>'bmi' IS NOT NULL AND NOT COALESCE(metadata->'bmi' ? 'weight_g', false) THEN
        metadata := jsonb_set(metadata, '{bmi}', COALESCE(NULLIF(metadata->'bmi', 'null'), '{}')
            || jsonb_build_object('weight_g', stored->'weight_g'));
    END IF;
    FOR k IN SELECT jsonb_object_keys((stored || incoming) - ARRAY[
        'id','user_id','calendar_date','measured_at_utc','created_at','metric_meta','source_type'
    ]) LOOP
        second := CASE k
            WHEN 'systolic' THEN 'diastolic'
            WHEN 'sleep_start_utc' THEN 'sleep_end_utc'
            WHEN 'spo2_pct' THEN CASE WHEN (stored || incoming) ? 'confidence' THEN 'confidence' END
        END;
        CONTINUE WHEN k IN ('diastolic', 'sleep_end_utc', 'confidence');
        present := stored->>k IS NOT NULL;
        offered := incoming->>k IS NOT NULL
            AND (k <> 'sleep_start_utc' OR incoming->>'sleep_end_utc' IS NOT NULL);
        IF present THEN
            previous := health_field_origin(metadata, k, old_label);
            IF k = 'sleep_start_utc' AND previous ? 'legacy' AND old_label = 'mobile'
               AND stored->>'sleep_start_utc' = stored->>'sleep_end_utc' THEN
                previous := previous || '{"placeholder":true}';
            END IF;
            metadata := jsonb_set(metadata, ARRAY[k], previous);
        END IF;
        CONTINUE WHEN NOT offered;
        observation := defaults || COALESCE(candidate->k, '{}');
        IF k = 'bmi' THEN
            observation := observation || jsonb_build_object('weight_g', incoming->'weight_g');
        END IF;
        IF present THEN
            -- Labels generated by an input form do not describe a change.
            CONTINUE WHEN src IN ('mobile','manual','manual_override')
                AND (k = 'title' OR (k = 'time_of_day' AND incoming->>k = 'daily_avg'));
            value_order := compare_health_values(k, incoming->k, stored->k);
            IF value_order = 0 AND second IS NOT NULL THEN
                value_order := compare_health_values(second, incoming->second, stored->second);
            END IF;
            verdict := COALESCE(NULLIF(compare_health_observations(k, observation, previous), 0), value_order);
            IF verdict <= 0 THEN
                IF src = 'manual' AND value_order <> 0 THEN
                    RAISE EXCEPTION 'health metric requires explicit override' USING ERRCODE = 'P4001';
                END IF;
                CONTINUE;
            END IF;
        END IF;
        stored := jsonb_set(stored, ARRAY[k], incoming->k);
        metadata := jsonb_set(metadata, ARRAY[k], observation);
        IF second IS NOT NULL THEN
            stored := jsonb_set(stored, ARRAY[second], COALESCE(incoming->second, 'null'));
        END IF;
    END LOOP;

    -- The row label is the best source among the stored values.
    FOR k, previous IN SELECT * FROM jsonb_each(metadata) LOOP
        CONTINUE WHEN jsonb_typeof(previous) <> 'object' OR stored->>k IS NULL;
        verdict := health_source_rank(k, previous);
        IF best IS NULL OR verdict > best
           OR (verdict = best AND previous->>'source' COLLATE "C" > label COLLATE "C") THEN
            best := verdict;
            label := previous->>'source';
        END IF;
    END LOOP;

    -- Facts about the row, not about one value. They stay when another
    -- source provides the values.
    IF (candidate->>'fit_offset')::int > COALESCE((metadata->>'fit_offset')::int, -86400) THEN
        metadata := jsonb_set(metadata, '{fit_offset}', candidate->'fit_offset');
    END IF;
    IF candidate ? 'date_only' THEN
        metadata := jsonb_set(metadata, '{date_only}', to_jsonb(
            (candidate->>'date_only')::boolean OR COALESCE((metadata->>'date_only')::boolean, false)));
    END IF;
    IF candidate->>'key' COLLATE "C" > COALESCE(metadata->>'key', '') COLLATE "C" THEN
        metadata := jsonb_set(metadata, '{key}', candidate->'key');
    END IF;

    RETURN incoming || stored || jsonb_build_object(
        'source_type', COALESCE(label, old_label, src), 'metric_meta', metadata);
END;
$$;

-- Whether a value was measured by a known source or was stored before sources
-- were recorded. meta is the row's metric_meta.
CREATE FUNCTION health_value_origin(meta jsonb, field text)
RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN health_field_origin(meta, field, NULL) ? 'legacy' THEN 'unknown' ELSE 'measured' END
$$;

-- Whether the source named only a date, no time. Entries written before this
-- was recorded are recognised by the fixed hour under which they were stored.
CREATE FUNCTION health_date_only(measured_at timestamptz, meta jsonb, source text)
RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN COALESCE(meta ? 'date_only', false) THEN (meta->>'date_only')::boolean
        ELSE (source = 'mobile' AND (measured_at AT TIME ZONE 'UTC')::time = '00:00')
          OR (source = 'manual' AND (measured_at AT TIME ZONE 'UTC')::time = '12:00') END
$$;

-- Calendar day of a reading stored as an instant: the day in the offset of
-- the device file, the named day if the source knows only a date, else the
-- day in the account zone, which the caller passes.
CREATE FUNCTION health_local_day(measured_at timestamptz, meta jsonb, source text, zone text)
RETURNS date LANGUAGE sql STABLE AS $$
    SELECT (CASE
        WHEN meta ? 'fit_offset' THEN
            (measured_at AT TIME ZONE 'UTC') + (meta->>'fit_offset')::int * interval '1 second'
        WHEN health_date_only(measured_at, meta, source) THEN measured_at AT TIME ZONE 'UTC'
        ELSE measured_at AT TIME ZONE COALESCE(NULLIF(zone, ''), 'UTC')
    END)::date
$$;
