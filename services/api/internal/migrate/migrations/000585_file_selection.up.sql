UPDATE skadia_rules.purpose SET rights=replace(rights,'last_login_at)','last_login_at,purge_started_at)')
WHERE task='upkeep' AND rel='users';
