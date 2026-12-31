-- The built-in map layer with closed trails, which admins can switch off or rename.
INSERT INTO system_layer_visibility (layer_key) VALUES ('trail_closures') ON CONFLICT DO NOTHING;
