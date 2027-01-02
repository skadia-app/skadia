-- The data areas an external access may change. No access has any until the
-- user grants them.
ALTER TABLE agent_accesses
    ADD COLUMN write_scopes JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD CONSTRAINT agent_accesses_write_scopes_external CHECK (
        jsonb_typeof(write_scopes) = 'array' AND (kind = 'external' OR write_scopes = '[]'::jsonb));

-- Changing needs reading. A process of an earlier version stores the readable
-- areas alone, so the table itself takes the other right away. Reading an area
-- again later does not bring it back.
CREATE FUNCTION public.agent_access_write_needs_read() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF jsonb_typeof(NEW.read_scopes) = 'array' AND jsonb_typeof(NEW.write_scopes) = 'array' THEN
        NEW.write_scopes := COALESCE((
            SELECT jsonb_agg(area ORDER BY place)
              FROM jsonb_array_elements(NEW.write_scopes) WITH ORDINALITY AS granted(area, place)
             WHERE NEW.read_scopes @> jsonb_build_array(area)), '[]'::jsonb);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER agent_access_write_needs_read BEFORE INSERT OR UPDATE OF read_scopes, write_scopes ON agent_accesses
FOR EACH ROW EXECUTE FUNCTION public.agent_access_write_needs_read();

-- One unread notice for each access says that changes wait for the user, also
-- when several are submitted at the same moment.
CREATE UNIQUE INDEX idx_notif_agent_waiting ON notifications (user_id, (data #>> '{params,access_id}'))
    WHERE category = 'agent' AND NOT read;

-- What a program outside of Skadia may change of a stored health row: it adds
-- values and corrects ordinary entries by a person or a program. A value with
-- any other recorded origin stays, as does one whose origin was never recorded.
-- An equal value is left out, or it would take over the origin and the next
-- call could change it. The sleep times count as one value, whose origin is
-- recorded with the start. A row with a value that stays also keeps its day.
CREATE FUNCTION health_program_entry(stored jsonb, incoming jsonb)
RETURNS jsonb LANGUAGE plpgsql STABLE AS $$
DECLARE
    metadata jsonb := COALESCE(NULLIF(stored->'metric_meta', 'null'), '{}');
    k text;
    origin jsonb;
    kept boolean := false;
BEGIN
    FOR k IN SELECT jsonb_object_keys(stored - ARRAY[
        'id','user_id','calendar_date','measured_at_utc','created_at','metric_meta','source_type','title','time_of_day'
    ]) LOOP
        CONTINUE WHEN stored->>k IS NULL;
        origin := health_field_origin(metadata, CASE k WHEN 'sleep_end_utc' THEN 'sleep_start_utc' ELSE k END, stored->>'source_type');
        CONTINUE WHEN origin->>'source' = 'manual' AND NOT origin ? 'legacy';
        -- No night, only the day of values that came without times.
        CONTINUE WHEN k IN ('sleep_start_utc', 'sleep_end_utc')
            AND (origin ? 'placeholder' OR stored->>'sleep_start_utc' = stored->>'sleep_end_utc');
        kept := true;
        CONTINUE WHEN incoming->>k IS NULL;
        IF compare_health_values(k, incoming->k, stored->k) <> 0 THEN
            RAISE EXCEPTION 'health metric requires explicit override' USING ERRCODE = 'P4001';
        END IF;
        incoming := jsonb_set(incoming, ARRAY[k], 'null');
    END LOOP;
    -- Whether the source named only a date decides about the day of a reading.
    IF kept AND stored ? 'measured_at_utc' THEN
        incoming := jsonb_set(incoming, '{metric_meta,date_only}', to_jsonb(COALESCE(health_date_only(
            (stored->>'measured_at_utc')::timestamptz, metadata, stored->>'source_type'), false)));
    END IF;
    RETURN incoming;
END;
$$;
