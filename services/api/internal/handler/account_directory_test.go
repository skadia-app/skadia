package handler

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestAccountDirectory(t *testing.T) {
	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	fixture := testdb.Open(t)
	me, other := uuid.NewString(), uuid.NewString()
	ctx := dbaccount.As(t.Context(), me)
	if _, err := fixture.Exec(ctx, `INSERT INTO users(id,username,library_dir_name) VALUES($1,$2,NULL),($3,$4,$5)`, me, "self-"+me, other, "peer-"+other, "folder-"+other); err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(ctx, "DELETE FROM users WHERE id IN ($1,$2)", me, other)
	if _, err := db.GetUserProfile(ctx, me); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetUserProfile(ctx, other); err == nil {
		t.Fatal("unexpected profile")
	}
	h := Handler{DB: db}
	for name, want := range map[string]string{"folder-" + other: "library_dir_name_taken", other: "library_dir_name_clashes_with_user_uuid", "own-" + me: "ok"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", strings.NewReader(`{"library_dir_name":"`+name+`"}`))
		rec := httptest.NewRecorder()
		h.updateLibraryDir(rec, req, me)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"`+want+`"}` {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	for _, active := range []bool{true, false, true} {
		if _, err := fixture.Exec(ctx, "UPDATE users SET deleted_at=CASE WHEN $1 THEN NULL ELSE now() END WHERE id=$2", active, other); err != nil {
			t.Fatal(err)
		}
		if taken, err := db.CheckUsernameCollision(ctx, "peer-"+other, me); err != nil || taken != active {
			t.Fatal(taken, err)
		}
		if ids, err := db.ListActiveUserIDs(dbaccount.System(ctx, dbaccount.Upkeep)); err != nil || slices.Contains(ids, other) != active {
			t.Fatal("active", err)
		}
		var kept bool
		if err := pool.QueryRow(ctx, "SELECT "+accesssql.AccountNotDeletedSQL("$1::uuid"), other).Scan(&kept); err != nil || kept != active {
			t.Fatal(kept, err)
		}
	}
}
