-- Documents belong to the account. Deleting equipment, a part or a service
-- clears the link instead of deleting the receipt with it, and a document
-- may exist without any subject (bookings and later assignments refer to
-- it by ID).
ALTER TABLE gear_documents
    DROP CONSTRAINT gear_documents_target_check,
    DROP CONSTRAINT gear_documents_gear_id_fkey,
    DROP CONSTRAINT gear_documents_component_id_fkey,
    DROP CONSTRAINT gear_documents_service_event_id_fkey,
    ADD CONSTRAINT gear_documents_gear_id_fkey
        FOREIGN KEY (gear_id) REFERENCES gear(id) ON DELETE SET NULL,
    ADD CONSTRAINT gear_documents_component_id_fkey
        FOREIGN KEY (component_id) REFERENCES gear_components(id) ON DELETE SET NULL,
    ADD CONSTRAINT gear_documents_service_event_id_fkey
        FOREIGN KEY (service_event_id) REFERENCES gear_service_events(id) ON DELETE SET NULL;

-- Deleting a service clears its documents' links through this index.
CREATE INDEX gear_documents_service_event_id_idx ON gear_documents (service_event_id)
    WHERE service_event_id IS NOT NULL;
