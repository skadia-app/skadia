-- Forgets what external programs imported. The activities and routes stay.
SELECT skadia_rules.release('agent_import_origins');
SELECT skadia_rules.release('agent_files');
DROP TABLE agent_import_origins, agent_files;
DELETE FROM skadia_rules.purpose WHERE rel IN ('agent_import_origins', 'agent_files');
DELETE FROM skadia_rules.tool_limit WHERE rel IN ('agent_import_origins', 'agent_files');
DELETE FROM skadia_rules.class WHERE rel IN ('agent_import_origins', 'agent_files');
