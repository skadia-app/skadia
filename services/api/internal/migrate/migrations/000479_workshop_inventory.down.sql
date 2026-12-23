-- Refuse an irreversible downgrade once an account depends on inventory.
DO $$
BEGIN
    IF EXISTS (SELECT FROM gear_components WHERE gear_id IS NULL)
       OR EXISTS (SELECT FROM workshop_accounts WHERE taken_over_at IS NOT NULL) THEN
        RAISE EXCEPTION 'workshop inventory in use, restore the pre-upgrade backup';
    END IF;
END $$;

ALTER POLICY user_isolation_direct ON gear_components
    USING (gear_id IN (SELECT id FROM gear WHERE user_id = current_setting('app.current_user_id')::uuid));
ALTER POLICY sql_agent_isolation ON gear_components
    USING (gear_id IN (SELECT id FROM public.gear WHERE user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY user_isolation_via_component ON gear_service_events
    USING (component_id IN (SELECT gc.id FROM public.gear_components gc JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY sql_agent_isolation ON gear_service_events
    USING (component_id IN (SELECT gc.id FROM public.gear_components gc JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY user_isolation_via_component ON gear_service_intervals
    USING (component_id IN (SELECT gc.id FROM public.gear_components gc JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));
ALTER POLICY sql_agent_isolation ON gear_service_intervals
    USING (component_id IN (SELECT gc.id FROM public.gear_components gc JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = nullif(current_setting('app.current_user_id', true), '')::uuid));

DROP TRIGGER workshop_component_identity ON gear_components;
DROP FUNCTION workshop_component_identity();
ALTER TABLE gear_components
    DROP CONSTRAINT gear_components_parent_component_id_fkey,
    DROP CONSTRAINT gear_components_owner_gear_fk,
    ALTER COLUMN gear_id SET NOT NULL,
    ADD CONSTRAINT gear_components_gear_id_fkey FOREIGN KEY (gear_id) REFERENCES gear(id) ON DELETE CASCADE,
    ADD CONSTRAINT gear_components_parent_component_id_fkey FOREIGN KEY (parent_component_id) REFERENCES gear_components(id) ON DELETE SET NULL,
    DROP COLUMN part_number,
    DROP COLUMN user_id;
ALTER TABLE gear DROP CONSTRAINT gear_owner_id_key;
DROP TABLE workshop_accounts;
