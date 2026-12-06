-- New accounts default to English. Existing rows keep their stored locale.
ALTER TABLE users ALTER COLUMN locale SET DEFAULT 'en';
