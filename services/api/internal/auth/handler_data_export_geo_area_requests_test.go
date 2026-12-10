package auth

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// The export holds the user's own area requests only, without the deciding
// admin.
func TestDataExportGeoAreaRequestsOwnOnlyWithoutDecidingAdmin(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := context.Background()
	userA := createUserForGearTest(t, pool)
	userB := createUserForGearTest(t, pool)
	admin := uuid.NewString()

	if _, err := pool.Exec(ctx, `
		INSERT INTO geo_area_requests (user_id, kind, region_id, features, note, status, decided_by, decided_at, decision_note)
		VALUES ($1, 'catalog', 'synthetic-region', '{osm_data}', 'Eigene Notiz', 'declined', $3::uuid, now(), 'Zu groß'),
		       ($2, 'catalog', 'other-region', '{elevation}', 'Fremde Notiz', 'pending', NULL, NULL, NULL)
	`, userA, userB, admin); err != nil {
		t.Fatalf("insert area requests: %v", err)
	}

	zipPath := runExportForUser(t, pool, userA)
	rows := readZIPEntry(t, zipPath, "data/geo_area_requests.json")
	if len(rows) != 1 {
		t.Fatalf("geo_area_requests rows = %d, want the user's one: %#v", len(rows), rows)
	}
	row := rows[0]
	if row["region_id"] != "synthetic-region" || row["note"] != "Eigene Notiz" || row["decision_note"] != "Zu groß" {
		t.Fatalf("exported request = %#v", row)
	}
	if _, ok := row["decided_by"]; ok {
		t.Fatalf("export names the deciding admin: %#v", row)
	}
}
