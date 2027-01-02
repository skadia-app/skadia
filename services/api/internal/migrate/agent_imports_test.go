package migrate

import "testing"

func TestMigration_AgentImports_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"agent_imports", "agent_receipts"}, "agent_files", "agent_import_origins")
}
