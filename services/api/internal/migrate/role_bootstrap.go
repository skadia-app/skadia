package migrate

import (
	"fmt"
	"strings"
)

// Older migrations mix cluster-wide login provisioning and database-local
// grants. Keep the published files intact. When replaying them, replace only
// the provisioning preamble. The installation_roles migration transfers the
// local grants and policies to dedicated roles, including on upgrades that
// already ran some or all of these migrations.
func bootstrapRoleSQL(filename, sql string) (string, error) {
	var role, boundary string
	switch filename {
	case "000111_skadia_readonly.up.sql":
		role, boundary = "skadia_readonly", "ALTER ROLE skadia_readonly SET statement_timeout = '5000';"
	case "000395_tile_server_role.up.sql":
		role, boundary = "skadia_tiles", "GRANT USAGE ON SCHEMA public TO skadia_tiles;"
	case "000411_sql_agent_role.up.sql":
		role, boundary = "skadia_sql_agent", "GRANT skadia_sql_agent TO skadia_readonly;"
	default:
		return sql, nil
	}
	_, grants, found := strings.Cut(sql, boundary)
	if !found || strings.Contains(grants, boundary) {
		return "", fmt.Errorf("unexpected role provisioning in %s", filename)
	}
	// Do not change credentials, settings or membership of an existing
	// cluster role. Other databases may still depend on that role.
	return fmt.Sprintf(`DO $bootstrap$
BEGIN
    -- Capture the original grant once, even when an upgrade replays
    -- several provisioning steps before the installation roles migration.
    CREATE TABLE IF NOT EXISTS public.skadia_bootstrap_connect AS
        SELECT EXISTS (
            SELECT FROM pg_database d, aclexplode(coalesce(d.datacl, acldefault('d', d.datdba))) a
            WHERE d.datname = current_database() AND a.grantee = 0 AND a.privilege_type = 'CONNECT'
        ) AS public_connect;
    EXECUTE format('REVOKE CONNECT ON DATABASE %%I FROM PUBLIC', current_database());
    BEGIN
        CREATE ROLE %s NOLOGIN;
    EXCEPTION WHEN duplicate_object OR unique_violation THEN
        NULL;
    END;
END
$bootstrap$;
GRANT USAGE ON SCHEMA public TO %s;
`, role, role) + grants, nil
}
