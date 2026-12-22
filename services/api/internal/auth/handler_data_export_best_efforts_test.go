package auth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestBestEffortExportRequiresOwnerAndParent(t *testing.T) {
	const ownerAndParent = "user_id = $1 AND activity_id IN (SELECT id FROM public.activities WHERE user_id = $1)"
	expected := map[string]string{
		"best_efforts":           ownerAndParent + " ORDER BY achieved_at DESC",
		"best_effort_exclusions": ownerAndParent,
	}
	for _, spec := range gdprExportTables() {
		if want, ok := expected[spec.table]; ok {
			if spec.where != want {
				t.Errorf("%s export must require both the row and its activity to belong to the exporting account", spec.table)
			}
			delete(expected, spec.table)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("missing best effort export entries: %v", expected)
	}
}

func TestDataExportBestEffortsOwnActivitiesOnly(t *testing.T) {
	pool := testdb.Open(t)
	first, second := uuid.NewString(), uuid.NewString()
	own, other := uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM activities WHERE user_id IN ($1,$2)", first, second); err != nil {
			t.Errorf("delete synthetic activities: %v", err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id IN ($1,$2)", first, second); err != nil {
			t.Errorf("delete synthetic accounts: %v", err)
		}
	})
	for _, account := range [][2]string{{first, own}, {second, other}} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,registration_source)
			VALUES ($1,$1::uuid::text,'test')`, account[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `INSERT INTO activities (id,user_id,sport_type,started_at)
			VALUES ($1,$2,'running',now())`, account[1], account[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `INSERT INTO best_efforts (activity_id,user_id,category,sport_group,elapsed_time_s,achieved_at)
			VALUES ($1,$2,'dist_5km','running',1000,now())`, account[1], account[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `INSERT INTO best_effort_exclusions (activity_id,user_id,category)
			VALUES ($1,$2,'dist_10km')`, account[1], account[0]); err != nil {
			t.Fatal(err)
		}
	}
	zipPath := runExportForUser(t, pool, first)
	for _, path := range []string{"data/best_efforts.json", "data/best_effort_exclusions.json"} {
		rows := readZIPEntry(t, zipPath, path)
		if len(rows) != 1 || rows[0]["activity_id"] != own || rows[0]["user_id"] != first {
			t.Fatalf("%s did not contain the account's own row", path)
		}
	}
}
