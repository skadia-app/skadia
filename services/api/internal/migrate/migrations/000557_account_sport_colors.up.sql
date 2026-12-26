ALTER TABLE users ADD COLUMN sport_colors jsonb NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(sport_colors) = 'object');
