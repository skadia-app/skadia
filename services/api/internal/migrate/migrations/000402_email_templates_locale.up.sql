-- Localized email templates: admin overrides are stored per (key, locale) and
-- queued email jobs remember the language they are rendered in.
--
-- Overrides that existed before this migration were written against the
-- German-only defaults, so they become German overrides. Jobs still queued at
-- migration time were enqueued for German rendering and stay German.
--
-- Rollout: stop or restart all API instances together. Instances that predate
-- this migration cannot run against the new schema: their SaveOverride uses
-- ON CONFLICT (key), which fails once the primary key is (key, locale), and
-- their template reads do not filter by locale.

ALTER TABLE email_templates
  ADD COLUMN locale TEXT NOT NULL DEFAULT 'de';

ALTER TABLE email_templates
  ALTER COLUMN locale DROP DEFAULT;

ALTER TABLE email_templates
  ADD CONSTRAINT email_templates_locale_supported_chk
  CHECK (locale IN ('de', 'en', 'fr', 'it', 'es'));

ALTER TABLE email_templates
  DROP CONSTRAINT email_templates_pkey;

ALTER TABLE email_templates
  ADD CONSTRAINT email_templates_pkey PRIMARY KEY (key, locale);

-- The default stays 'de': current code always writes the locale explicitly,
-- so the default only applies to rows from writers that predate this column.
-- Those writers rendered every email with the German templates, so German is
-- the language their jobs were meant for.
ALTER TABLE email_outbox
  ADD COLUMN locale TEXT NOT NULL DEFAULT 'de';

ALTER TABLE email_outbox
  ADD CONSTRAINT email_outbox_locale_supported_chk
  CHECK (locale IN ('de', 'en', 'fr', 'it', 'es'));
