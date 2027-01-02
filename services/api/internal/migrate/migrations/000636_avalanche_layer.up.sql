-- The built-in map layer with avalanche reports, which admins can switch off or rename.
INSERT INTO system_layer_visibility (layer_key) VALUES ('avalanche_reports') ON CONFLICT DO NOTHING;
