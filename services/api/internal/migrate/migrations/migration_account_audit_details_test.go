package migrations_test

import "testing"

func TestMigration_AccountAuditDetails_HistoryAndRollingUpgrade(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := migrationSQLFilesByTopic(t, "account_audit_details")
	apply := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	// A detached actor and a missing target ID are both valid in old records.
	cases := []struct{ event, before, after string }{
		{"admin_delete_user", `{"target_username":"sample","target_user_id":"id1"}`, `{"target_user_id":"id1"}`},
		{"admin_create_user", `{"target_email":"sample@example.test","method":"invite"}`, `{"method":"invite"}`},
		{"email_changed", `{"old_email":"old@example.test","new_email":"new@example.test"}`, ""},
		{"bootstrap_admin_created", `{"username":"sample"}`, ""},
		{"gdpr_purge_completed", `{"user_id":"id1","activities":3}`, `{"user_id":"id1","activities":3}`},
		{"other", `{"username":"other"}`, `{"username":"other"}`},
	}
	insert := func() []int64 {
		t.Helper()
		ids := make([]int64, len(cases))
		for i, tc := range cases {
			if err := tx.QueryRow(ctx, `INSERT INTO auth_audit_log(event_type, details) VALUES ($1, $2) RETURNING id`,
				tc.event, tc.before).Scan(&ids[i]); err != nil {
				t.Fatal(err)
			}
		}
		return ids
	}
	check := func(ids []int64, migrated bool) {
		t.Helper()
		for i, tc := range cases {
			want := tc.before
			if migrated {
				want = tc.after
			}
			var matches bool
			if err := tx.QueryRow(ctx, `SELECT details IS NOT DISTINCT FROM NULLIF($2, '')::jsonb
				FROM auth_audit_log WHERE id = $1 AND event_type = $3`, ids[i], want, tc.event).Scan(&matches); err != nil {
				t.Fatal(err)
			}
			if !matches {
				t.Errorf("%s: expected details %q", tc.event, want)
			}
		}
	}
	apply(down)
	history := insert()
	check(history, false)
	apply(up)
	check(history, true)
	check(insert(), true)
	apply(down)
	check(history, true) // A rollback cannot reconstruct discarded fields.
	check(insert(), false)
}
