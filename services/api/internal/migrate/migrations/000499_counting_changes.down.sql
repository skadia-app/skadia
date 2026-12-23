-- Drops the pending changes: stored results that were due for a refresh stay
-- as they are until the next change or import of the account.
DROP TRIGGER IF EXISTS counting_changes_delete ON activity_fusion_memberships;
DROP TRIGGER IF EXISTS counting_changes_insert ON activity_fusion_memberships;
DROP TRIGGER IF EXISTS counting_changes_delete ON activities;
DROP TRIGGER IF EXISTS counting_changes_update ON activities;
DROP FUNCTION IF EXISTS counting_changes_from_fusion();
DROP FUNCTION IF EXISTS counting_changes_from_activity();
DROP TABLE IF EXISTS counting_changes;
