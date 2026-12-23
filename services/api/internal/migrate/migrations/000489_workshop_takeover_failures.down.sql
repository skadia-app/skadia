UPDATE workshop_takeover_checks SET outcome='pending', reason='', details='{}', attempts=0, last_error=NULL
WHERE outcome='failed';
ALTER TABLE workshop_takeover_checks DROP COLUMN IF EXISTS admin_notified_at;
ALTER TABLE workshop_takeover_checks DROP CONSTRAINT IF EXISTS workshop_takeover_checks_outcome_check;
ALTER TABLE workshop_takeover_checks ADD CONSTRAINT workshop_takeover_checks_outcome_check
    CHECK (outcome IN ('pending','activated','unbalanced','blocked','error'));
