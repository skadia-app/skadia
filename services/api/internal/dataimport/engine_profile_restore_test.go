package dataimport

import (
	"context"
	"testing"
)

// An import into an account that is marked as deleted restores it and makes
// the segments it rode due for new ranks and counts.
func TestProfileImportRestoresTheAccountOnSegments(t *testing.T) {
	pool := testDB(t)
	user := createTestUser(t, pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { exec(`DELETE FROM counting_changes WHERE user_id = $1`, user) })
	exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, user)
	exec(`DELETE FROM counting_changes WHERE user_id = $1`, user)

	source := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: map[string]any{"max_hr_bpm": 181}}))
	if _, err := newEngine(pool).runPhase1(t.Context(), ImportInput{Source: source, TargetUserID: user}, nil, &ImportResult{}); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*) FROM counting_changes c JOIN users u ON u.id = c.user_id
		WHERE c.user_id = $1 AND c.activity_id IS NULL AND u.deleted_at IS NULL`, user).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Errorf("the restored account is queued %d times, want once", queued)
	}
}
