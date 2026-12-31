package database

import "testing"

func TestLegacyMountWindowSQLKeepsTimeBounds(t *testing.T) {
	// Keep the full expression, including NULL handling, comparison operators,
	// timestamp literals and selected columns, unchanged.
	const from, to = "COALESCE(started, installed)", "removed"
	const want = "CASE WHEN COALESCE(started, installed) >= '0001-01-02 00:00:00+00' AND COALESCE(started, installed) < '9999-12-31 00:00:00+00' THEN COALESCE(started, installed) ELSE '0001-01-01 00:00:00+00'::timestamptz END, " +
		"CASE WHEN removed >= '0001-01-02 00:00:00+00' AND removed < '9999-12-31 00:00:00+00' THEN removed ELSE '0001-01-01 00:00:00+00'::timestamptz END, " +
		"COALESCE(COALESCE(started, installed) >= '9999-12-31 00:00:00+00', false) OR COALESCE(removed < '0001-01-02 00:00:00+00', false)"
	if got := mountWindowSQL(from, to); got != want {
		t.Fatalf("mount window SQL = %q; want %q", got, want)
	}
}
