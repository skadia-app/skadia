UPDATE skadia_rules.purpose SET rights=replace(rights,'last_login_at,purge_started_at)','last_login_at)')
WHERE task='upkeep' AND rel='users';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='users';
