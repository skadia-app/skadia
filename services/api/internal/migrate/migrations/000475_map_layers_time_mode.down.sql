-- Older versions do not know {time}. Without the parameter a service shows its
-- current state.
UPDATE user_map_layers
SET url_template = regexp_replace(regexp_replace(url_template, '&time=\{time\}', '', 'i'), '\?time=\{time\}&?', '?', 'i')
WHERE url_template LIKE '%{time}%';
ALTER TABLE user_map_layers
    DROP CONSTRAINT IF EXISTS user_map_layers_time_overlay_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_time_mode_check,
    DROP COLUMN IF EXISTS time_mode;
UPDATE map_layers
SET url_template = regexp_replace(regexp_replace(url_template, '&time=\{time\}', '', 'i'), '\?time=\{time\}&?', '?', 'i')
WHERE url_template LIKE '%{time}%';
ALTER TABLE map_layers
    DROP CONSTRAINT IF EXISTS map_layers_time_overlay_check,
    DROP CONSTRAINT IF EXISTS map_layers_time_mode_check,
    DROP COLUMN IF EXISTS time_mode;
