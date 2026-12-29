DELETE FROM skadia_rules.purpose WHERE task='removal' AND rel='auth_audit_log';
UPDATE skadia_rules.purpose SET rights=replace(rights,'hotfolder_enabled,last_login_at)','hotfolder_enabled)')
WHERE task='upkeep' AND rel='users';
DELETE FROM skadia_rules.purpose WHERE task='upkeep'
    AND rel IN ('recording_groups','recording_group_members','activity_sport_changes');
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c
WHERE rel IN ('auth_audit_log','users','recording_groups','recording_group_members','activity_sport_changes');
