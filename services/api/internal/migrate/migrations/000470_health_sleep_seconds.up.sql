-- Time asleep in one night, the single rule for every reader: the sum of the
-- recorded stages without the time awake. A night without stages counts from
-- falling asleep to waking. NULL if neither is known; a stored night whose
-- start equals its end only holds other values, such as a score.
CREATE FUNCTION health_sleep_seconds(deep integer, light integer, rem integer, started timestamptz, ended timestamptz)
RETURNS integer LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN COALESCE(deep, 0) + COALESCE(light, 0) + COALESCE(rem, 0) > 0
            THEN COALESCE(deep, 0) + COALESCE(light, 0) + COALESCE(rem, 0)
        WHEN ended > started THEN extract(epoch FROM ended - started)::integer
    END
$$;
