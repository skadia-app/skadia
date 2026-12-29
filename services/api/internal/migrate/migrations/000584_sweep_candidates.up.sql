-- Select recent logins and due sport work without reading the sport data.
UPDATE skadia_rules.purpose SET rights=replace(rights,'hotfolder_enabled)','hotfolder_enabled,last_login_at)')
WHERE task='upkeep' AND rel='users';
INSERT INTO skadia_rules.purpose(task,rel,rights) VALUES
    ('upkeep','recording_groups','SELECT (id,user_id,sport_retry_at)'),
    ('upkeep','recording_group_members','SELECT (group_id,sport_sync)'),
    ('upkeep','activity_sport_changes','SELECT (activity_id,retry_at)');
-- Retain retry order after completed job rows have expired.
INSERT INTO skadia_rules.purpose(task,rel,rights,rows_only) VALUES
    ('removal','auth_audit_log','SELECT (user_id,event_type,created_at)',$q$event_type = 'gdpr_purge_started'$q$);
