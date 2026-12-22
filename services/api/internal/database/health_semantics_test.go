package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func insertHealthTestUser(t *testing.T, db *DB, timezone string) string {
	t.Helper()
	uid := uuid.New().String()
	uname := "healthsem_" + uid[:8]
	if _, err := db.Pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, display_name, timezone) VALUES ($1, $2, $3, 'Health Sem', $4)`,
		uid, uname, uname+"@example.test", timezone); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"health_monitoring_samples", "health_snapshots", "health_daily_summary", "health_sleep", "health_readiness_scores", "health_training_load", "health_blood_pressure", "health_weight_entries", "health_hrv_night_values"} {
			if _, err := db.Pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id = $1", uid); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
	})
	return uid
}
