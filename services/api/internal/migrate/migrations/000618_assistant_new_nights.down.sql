UPDATE skadia_rules.tool_limit SET insert_columns = '{}' WHERE rel = 'health_sleep';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel = 'health_sleep';
