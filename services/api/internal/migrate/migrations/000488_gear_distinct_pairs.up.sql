-- Two pieces of equipment the user keeps apart. The pair is unordered and
-- names no attributes, so renaming either item does not undo the decision.
CREATE TABLE gear_distinct_pairs (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    gear_a uuid NOT NULL,
    gear_b uuid NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, gear_a, gear_b),
    CHECK (gear_a < gear_b),
    CONSTRAINT gear_distinct_pairs_gear_a_owner
        FOREIGN KEY (user_id, gear_a) REFERENCES gear(user_id, id) ON DELETE CASCADE,
    CONSTRAINT gear_distinct_pairs_gear_b_owner
        FOREIGN KEY (user_id, gear_b) REFERENCES gear(user_id, id) ON DELETE CASCADE
);
CREATE INDEX gear_distinct_pairs_gear_b ON gear_distinct_pairs (user_id, gear_b);
ALTER TABLE gear_distinct_pairs ENABLE ROW LEVEL SECURITY;
CREATE POLICY gear_distinct_pairs_owner ON gear_distinct_pairs
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);

-- Every writer may name the items in any order, also a restore that gives
-- them new ids.
CREATE FUNCTION gear_distinct_pairs_order() RETURNS trigger LANGUAGE plpgsql
    SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    first uuid := least(NEW.gear_a, NEW.gear_b);
BEGIN
    NEW.gear_b := greatest(NEW.gear_a, NEW.gear_b);
    NEW.gear_a := first;
    RETURN NEW;
END $$;
CREATE TRIGGER gear_distinct_pairs_order BEFORE INSERT OR UPDATE OF gear_a, gear_b ON gear_distinct_pairs
    FOR EACH ROW EXECUTE FUNCTION gear_distinct_pairs_order();
