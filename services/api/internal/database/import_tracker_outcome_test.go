package database_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// An import that is canceled does not stay in progress in the import log.
func TestImportOutcomeIsWrittenAfterACancellation(t *testing.T) {
	pool, accounts := strict.Open(t)
	db, fixture := &database.DB{Pool: pool, Accounts: accounts}, testdb.Open(t)
	name := "import-outcome-" + uuid.NewString()
	var user string
	if err := fixture.QueryRow(t.Context(), `INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.com").Scan(&user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fixture.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user); err != nil {
			t.Error(err)
		}
	})
	for want, finish := range map[string]func(context.Context, *database.ImportTracker){
		"completed": func(ctx context.Context, tracker *database.ImportTracker) { tracker.Completed(ctx, "") },
		"skipped":   func(ctx context.Context, tracker *database.ImportTracker) { tracker.Skipped(ctx, "duplicate", nil) },
		"error": func(ctx context.Context, tracker *database.ImportTracker) {
			tracker.Error(ctx, errors.New("synthetic"))
		},
		"queued": func(ctx context.Context, tracker *database.ImportTracker) { tracker.Queued(ctx, uuid.NewString()) },
	} {
		ctx, cancel := context.WithCancel(dbaccount.As(t.Context(), user))
		tracker := db.NewImportTracker(ctx, user, "upload", "synthetic.jpg", nil, nil, model.ImportTypePhoto)
		cancel()
		finish(ctx, tracker)
		var got string
		if err := fixture.QueryRow(t.Context(), `SELECT status FROM import_log WHERE id = $1`, tracker.LogID()).Scan(&got); err != nil || got != want {
			t.Errorf("status = %s, %v, want %s", got, err, want)
		}
	}
}
