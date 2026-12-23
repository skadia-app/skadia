-- An attempt to switch an account ends as 'failed' when repeating it cannot
-- help or the last retry failed. It has no retry time: changed equipment
-- data or another build of the server start the next evaluation.
ALTER TABLE workshop_takeover_checks DROP CONSTRAINT IF EXISTS workshop_takeover_checks_outcome_check;
ALTER TABLE workshop_takeover_checks ADD CONSTRAINT workshop_takeover_checks_outcome_check
    CHECK (outcome IN ('pending','activated','unbalanced','blocked','error','failed'));
-- Set on the account whose failure the administrators were told about.
-- While one such failure is unresolved, further ones only reach the log.
ALTER TABLE workshop_takeover_checks ADD COLUMN IF NOT EXISTS admin_notified_at timestamptz;
