DROP POLICY IF EXISTS user_isolation_via_activity ON recording_group_members;
DROP POLICY IF EXISTS user_isolation_direct ON activity_fusion_memberships;
DO $$
BEGIN
    EXECUTE format('REVOKE SELECT ON recording_group_members, activity_fusion_memberships FROM %I',
                   public.skadia_db_role('skadia_readonly'));
END $$;
ALTER TABLE recording_group_members DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_fusion_memberships DISABLE ROW LEVEL SECURITY;

-- Previously interrupted jobs must not be restarted by a rollback.
DROP INDEX IF EXISTS idx_bg_jobs_one_running_rule_apply;
ALTER TABLE automation_rules
    DROP COLUMN IF EXISTS version,
    DROP COLUMN IF EXISTS updated_at;
