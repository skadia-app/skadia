-- Reverts to one admin override per template key.
--
-- Only German overrides survive: before localization every override replaced
-- the German default, so the German row is the one that keeps its meaning.
-- Overrides in other languages cannot be represented in the single-version
-- schema and are deleted. Queued jobs lose their language and render with the
-- single remaining template set.

ALTER TABLE email_outbox
  DROP CONSTRAINT IF EXISTS email_outbox_locale_supported_chk;

ALTER TABLE email_outbox
  DROP COLUMN IF EXISTS locale;

DELETE FROM email_templates
 WHERE locale <> 'de';

ALTER TABLE email_templates
  DROP CONSTRAINT email_templates_pkey;

ALTER TABLE email_templates
  ADD CONSTRAINT email_templates_pkey PRIMARY KEY (key);

ALTER TABLE email_templates
  DROP CONSTRAINT IF EXISTS email_templates_locale_supported_chk;

ALTER TABLE email_templates
  DROP COLUMN locale;
