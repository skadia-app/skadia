DROP TRIGGER register_import_gear_assignment ON activity_gear_assignments;
DROP FUNCTION register_import_gear_assignment();
DROP TRIGGER mark_rule_gear_handoff ON activities;
DROP FUNCTION mark_rule_gear_handoff();
DROP INDEX activities_pending_rule_gear;
ALTER TABLE activities DROP COLUMN rule_gear_handoff_until, DROP COLUMN rule_pending_gear_ids, DROP COLUMN rule_unavailable_sources;
DROP TRIGGER revoke_changed_gear_delivery ON automation_rules;
DROP FUNCTION revoke_changed_gear_delivery();
ALTER TABLE automation_rules DROP COLUMN gear_delivery_digest;
