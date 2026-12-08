package database

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestSystemJobCompletion_NotifiesActiveAdminsOnFailure(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	jobType := "sysnotify_" + uuid.NewString()[:8]
	newUser := func(admin, deleted bool) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, deleted_at)
			VALUES ($1, $2, $3, true, 'test', $4, CASE WHEN $5::boolean THEN now() END)`,
			id, "sysn_"+id[:8], "sysn_"+id[:8]+"@example.com", admin, deleted); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}
	admin1 := newUser(true, false)
	admin2 := newUser(true, false)
	deletedAdmin := newUser(true, true)
	plainUser := newUser(false, false)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE job_type = $1`, jobType)
	})

	count := func(userID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM notifications
			 WHERE user_id = $1 AND data->'params'->>'jobType' = $2`, userID, jobType).Scan(&n); err != nil {
			t.Fatalf("count notifications: %v", err)
		}
		return n
	}
	runSystemJob := func(failed bool, errText string) {
		t.Helper()
		id, err := db.InsertBackgroundJob(ctx, SystemJobUserID, jobType, nil, nil, 0)
		if err != nil {
			t.Fatalf("insert system job: %v", err)
		}
		if err := db.CompleteBackgroundJob(ctx, id, failed, errText); err != nil {
			t.Fatalf("complete system job: %v", err)
		}
	}

	// Success notifies nobody.
	runSystemJob(false, "")
	for _, u := range []string{admin1, admin2, deletedAdmin, plainUser} {
		if n := count(u); n != 0 {
			t.Fatalf("success: user %s got %d notifications, want 0", u, n)
		}
	}

	// Cancelled and shut-down runs notify nobody.
	runSystemJob(true, "cancelled")
	runSystemJob(true, "shutdown")
	if n := count(admin1); n != 0 {
		t.Fatalf("cancelled/shutdown: admin got %d notifications, want 0", n)
	}

	// A failure notifies each active admin once.
	runSystemJob(true, "boom")
	if count(admin1) != 1 || count(admin2) != 1 {
		t.Fatalf("failure: admins got (%d, %d) notifications, want (1, 1)", count(admin1), count(admin2))
	}
	if count(deletedAdmin) != 0 || count(plainUser) != 0 {
		t.Fatalf("failure: deleted admin / plain user got (%d, %d), want (0, 0)", count(deletedAdmin), count(plainUser))
	}
	var category string
	if err := pool.QueryRow(ctx, `SELECT category FROM notifications WHERE user_id = $1 AND data->'params'->>'jobType' = $2`,
		admin1, jobType).Scan(&category); err != nil || category != "job_error" {
		t.Fatalf("category = %q (%v), want job_error", category, err)
	}

	// A second failure within 24 h is deduplicated per admin and job type;
	// an admin without a recent one still gets it.
	if _, err := pool.Exec(ctx, `DELETE FROM notifications WHERE user_id = $1`, admin2); err != nil {
		t.Fatalf("clear admin2: %v", err)
	}
	runSystemJob(true, "boom again")
	if count(admin1) != 1 || count(admin2) != 1 {
		t.Fatalf("dedup: admins got (%d, %d) notifications, want (1, 1)", count(admin1), count(admin2))
	}

	// The same helper works inside a transaction.
	if _, err := pool.Exec(ctx, `DELETE FROM notifications WHERE user_id IN ($1, $2)`, admin1, admin2); err != nil {
		t.Fatalf("clear: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := NotifyAdminsOfSystemJobFailure(ctx, tx, jobType, nil, "interrupted"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("NotifyAdminsOfSystemJobFailure in tx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if count(admin1) != 1 || count(admin2) != 1 {
		t.Fatalf("tx: admins got (%d, %d) notifications, want (1, 1)", count(admin1), count(admin2))
	}

	// A failure of the admin's own job of that type does not suppress the
	// system notification.
	if _, err := pool.Exec(ctx, `DELETE FROM notifications WHERE user_id IN ($1, $2)`, admin1, admin2); err != nil {
		t.Fatalf("clear: %v", err)
	}
	own, err := db.InsertBackgroundJob(ctx, admin1, jobType, nil, nil, 0)
	if err != nil {
		t.Fatalf("insert own job: %v", err)
	}
	if err := db.CompleteBackgroundJob(ctx, own, true, "own failure"); err != nil {
		t.Fatalf("complete own job: %v", err)
	}
	if count(admin1) != 1 {
		t.Fatalf("own failure: admin got %d notifications, want 1", count(admin1))
	}
	runSystemJob(true, "boom")
	if count(admin1) != 2 || count(admin2) != 1 {
		t.Fatalf("system failure after own failure: admins got (%d, %d), want (2, 1)", count(admin1), count(admin2))
	}
}

// An admin's cancellation or an orderly shutdown of a user's job notifies
// nobody; an ordinary failure still notifies the user.
func TestUserJobCompletion_StopsNotifyNobody(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	jobType := "usrstop_" + uuid.NewString()[:8]
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, userID, "usrstop_"+userID[:8], "usrstop_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM notifications WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM background_jobs WHERE job_type = $1`, jobType)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1 AND data->'params'->>'jobType' = $2`,
			userID, jobType).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, errText := range []string{"cancelled", "shutdown", "boom"} {
		id, err := db.InsertBackgroundJob(ctx, userID, jobType, nil, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.CompleteBackgroundJob(ctx, id, true, errText); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 1 {
		t.Fatalf("notifications = %d, want 1 (only the ordinary failure)", n)
	}
}
