ALTER TABLE gear_components DROP CONSTRAINT gear_components_parent_component_id_fkey;
ALTER TABLE gear_components
    ADD CONSTRAINT gear_components_parent_component_id_fkey
    FOREIGN KEY (parent_component_id) REFERENCES gear_components (id);
