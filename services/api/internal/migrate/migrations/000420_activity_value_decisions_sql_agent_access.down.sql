DROP POLICY IF EXISTS sql_agent_isolation ON activity_value_decisions;
REVOKE SELECT ON activity_value_decisions FROM skadia_sql_agent;
