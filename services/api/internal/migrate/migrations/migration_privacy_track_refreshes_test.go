package migrations_test

import "testing"

func TestMigration_PrivacyTrackRefreshes_RoundTrip(t *testing.T) {
	checkOnlyTheTableOwnerReads(t, "privacy_track_refreshes")
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	for _, file := range []string{"*_privacy_track_refreshes.down.sql", "*_privacy_track_refreshes.up.sql"} {
		if _, err := tx.Exec(ctx, readMigrationSQL(t, file)); err != nil {
			t.Fatal(err)
		}
	}
	var empty, rls bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM privacy_track_refreshes), relrowsecurity FROM pg_class WHERE oid='privacy_track_refreshes'::regclass`).Scan(&empty, &rls); err != nil || !empty || !rls {
		t.Fatalf("empty %t, RLS %t, error %v", empty, rls, err)
	}
}
