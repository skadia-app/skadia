-- Keep physical identity independent of the current equipment location.
CREATE TABLE workshop_accounts (
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    last_part_number bigint NOT NULL DEFAULT 0 CHECK (last_part_number >= 0),
    zone text NOT NULL DEFAULT 'UTC' CHECK (zone <> ''),
    revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
    taken_over_at timestamptz
);
ALTER TABLE workshop_accounts ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_accounts
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);

-- Parts move to per-owner references below. A part whose parent part
-- belongs to another account's equipment cannot keep that link; stop with
-- a count instead of a bare constraint error, so the operator can repair
-- the links before upgrading.
DO $$
DECLARE
    crossed bigint;
BEGIN
    SELECT count(*) INTO crossed
    FROM gear_components c
    JOIN gear g ON g.id = c.gear_id
    JOIN gear_components p ON p.id = c.parent_component_id
    LEFT JOIN gear pg ON pg.id = p.gear_id
    WHERE pg.user_id IS DISTINCT FROM g.user_id;
    IF crossed > 0 THEN
        RAISE EXCEPTION 'workshop inventory: % component(s) reference a parent component of another account', crossed
            USING HINT = 'Clear parent_component_id of these components or move them to the parent''s owner, then upgrade again.';
    END IF;
END $$;

ALTER TABLE gear ADD CONSTRAINT gear_owner_id_key UNIQUE (user_id, id);
ALTER TABLE gear_components
    ADD COLUMN user_id uuid REFERENCES users(id) ON DELETE CASCADE,
    ADD COLUMN part_number bigint CHECK (part_number > 0),
    ALTER COLUMN gear_id DROP NOT NULL;

WITH numbered AS (
    SELECT c.id, g.user_id, row_number() OVER (PARTITION BY g.user_id ORDER BY c.id) AS n
    FROM gear_components c JOIN gear g ON g.id = c.gear_id
)
UPDATE gear_components c SET user_id = n.user_id, part_number = n.n
FROM numbered n WHERE c.id = n.id;

INSERT INTO workshop_accounts (user_id, last_part_number)
SELECT user_id, max(part_number) FROM gear_components GROUP BY user_id;

ALTER TABLE gear_components
    ALTER COLUMN user_id SET NOT NULL,
    ALTER COLUMN part_number SET NOT NULL,
    ADD CONSTRAINT gear_components_owner_number UNIQUE (user_id, part_number),
    ADD CONSTRAINT gear_components_owner_id UNIQUE (user_id, id),
    DROP CONSTRAINT gear_components_gear_id_fkey,
    DROP CONSTRAINT gear_components_parent_component_id_fkey,
    ADD CONSTRAINT gear_components_owner_gear_fk
        FOREIGN KEY (user_id, gear_id) REFERENCES gear(user_id, id) ON DELETE SET NULL (gear_id),
    ADD CONSTRAINT gear_components_parent_component_id_fkey
        FOREIGN KEY (user_id, parent_component_id) REFERENCES gear_components(user_id, id) ON DELETE SET NULL (parent_component_id);

-- Legacy writers supply only gear_id. Restored numbers advance the same
-- per-owner allocator so neither concurrent inserts nor deletions reuse IDs.
CREATE FUNCTION workshop_component_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.user_id IS DISTINCT FROM OLD.user_id OR NEW.part_number IS DISTINCT FROM OLD.part_number THEN
            RAISE EXCEPTION 'component identity is immutable' USING ERRCODE = '23514';
        END IF;
        IF OLD.gear_id IS NOT NULL AND NEW.gear_id IS NULL AND NEW.status = 'active' THEN
            NEW.status := 'stored';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.user_id IS NULL THEN
        SELECT user_id INTO NEW.user_id FROM gear WHERE id = NEW.gear_id;
    END IF;
    IF NEW.part_number IS NULL THEN
        INSERT INTO workshop_accounts (user_id, last_part_number) VALUES (NEW.user_id, 1)
        ON CONFLICT (user_id) DO UPDATE SET last_part_number = workshop_accounts.last_part_number + 1
        RETURNING last_part_number INTO NEW.part_number;
    ELSE
        INSERT INTO workshop_accounts (user_id, last_part_number) VALUES (NEW.user_id, NEW.part_number)
        ON CONFLICT (user_id) DO UPDATE SET last_part_number = greatest(workshop_accounts.last_part_number, EXCLUDED.last_part_number);
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER workshop_component_identity
    BEFORE INSERT OR UPDATE OF user_id, part_number, gear_id ON gear_components
    FOR EACH ROW EXECUTE FUNCTION workshop_component_identity();

ALTER POLICY user_isolation_direct ON gear_components
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
ALTER POLICY sql_agent_isolation ON gear_components
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
ALTER POLICY user_isolation_via_component ON gear_service_events
    USING (component_id IN (SELECT c.id FROM public.gear_components c
        WHERE c.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY sql_agent_isolation ON gear_service_events
    USING (component_id IN (SELECT c.id FROM public.gear_components c
        WHERE c.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY user_isolation_via_component ON gear_service_intervals
    USING (component_id IN (SELECT c.id FROM public.gear_components c
        WHERE c.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY sql_agent_isolation ON gear_service_intervals
    USING (component_id IN (SELECT c.id FROM public.gear_components c
        WHERE c.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
