package database

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestExportImportJobMissingError(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for _, source := range []string{"garmin", "strava"} {
		t.Run(source, func(t *testing.T) {
			get := db.GetGarminImportJob
			if source == "strava" {
				get = db.GetStravaImportJob
			}
			_, err := get(context.Background(), uuid.NewString(), uuid.NewString())
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("missing error = %v, want pgx.ErrNoRows", err)
			}
		})
	}
}
