-- The SQL agent may read the requesting user's value decisions: the table is
-- in its TableWhitelist, which must match the SELECT grants of the
-- skadia_sql_agent role 1:1. Row-level security is already enabled on the
-- table (activity_value_decisions); this adds the role's own policy, the same
-- direct user_id isolation the role has on activities.
GRANT SELECT ON activity_value_decisions TO skadia_sql_agent;

DROP POLICY IF EXISTS sql_agent_isolation ON activity_value_decisions;
CREATE POLICY sql_agent_isolation ON activity_value_decisions FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
