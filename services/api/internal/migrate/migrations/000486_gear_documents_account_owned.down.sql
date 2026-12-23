DROP INDEX IF EXISTS gear_documents_service_event_id_idx;

-- Documents that lost their subject while the up migration was active stay;
-- the restored check applies to new and changed rows only.
ALTER TABLE gear_documents
    DROP CONSTRAINT gear_documents_gear_id_fkey,
    DROP CONSTRAINT gear_documents_component_id_fkey,
    DROP CONSTRAINT gear_documents_service_event_id_fkey,
    ADD CONSTRAINT gear_documents_gear_id_fkey
        FOREIGN KEY (gear_id) REFERENCES gear(id) ON DELETE CASCADE,
    ADD CONSTRAINT gear_documents_component_id_fkey
        FOREIGN KEY (component_id) REFERENCES gear_components(id) ON DELETE CASCADE,
    ADD CONSTRAINT gear_documents_service_event_id_fkey
        FOREIGN KEY (service_event_id) REFERENCES gear_service_events(id) ON DELETE CASCADE,
    ADD CONSTRAINT gear_documents_target_check CHECK (
        gear_id IS NOT NULL OR component_id IS NOT NULL OR service_event_id IS NOT NULL
    ) NOT VALID;
