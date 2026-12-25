package dataimport

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A zone that comes with an account hides what the account already shows, as a
// new zone does.
func TestImportedPrivacyZoneHidesPlacesAndRegions(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	db := &database.DB{Pool: pool}
	place, err := db.CreateTargetPlace(t.Context(), userID, model.TargetPlaceCreate{PlaceKind: "custom",
		Name: "place", Visibility: "public", OriginKey: "manual", GeometryGeoJSON: `{"type":"Point","coordinates":[9.5,46.5]}`})
	if err != nil {
		t.Fatal(err)
	}
	region, err := db.CreateTargetRegion(t.Context(), userID, model.TargetRegionCreate{RegionKind: "custom",
		Name: "region", Visibility: "public", OriginKey: "manual",
		GeometryGeoJSON: `{"type":"Polygon","coordinates":[[[9.4,46.4],[9.6,46.4],[9.6,46.6],[9.4,46.4]]]}`})
	if err != nil {
		t.Fatal(err)
	}

	sourceUserID := uuid.NewString()
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_privacy_zones": {"id", "user_id", "name", "center", "radius_m"}},
		extraFiles: map[string][]byte{"data/user_privacy_zones.json": mustMarshalJSON(t, []map[string]any{{
			"id": uuid.NewString(), "user_id": sourceUserID, "name": "Synthetic Zone",
			"center": map[string]any{"type": "Point", "coordinates": []any{9.5, 46.5}}, "radius_m": 150,
		}})},
	})
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var visible int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*) FROM target_object_search_projection WHERE object_id = ANY($1::uuid[]) AND visibility <> 'private'`,
		[]string{place.ID, region.ID}).Scan(&visible); err != nil || visible != 0 {
		t.Errorf("%d of place and region are still visible, %v", visible, err)
	}
}

// No zone changes while the import writes places. It would miss them, and they
// would miss the new zone when they are shown right after the import.
func TestImportKeepsPrivacyZonesWhileItWritesPlaces(t *testing.T) {
	pool := testDB(t)
	userID, sourceUserID := createTestUser(t, pool), uuid.NewString()
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"target_places": {"id", "owner_user_id", "name", "place_kind", "geom", "visibility", "origin_key"}},
		extraFiles: map[string][]byte{"data/target_places.json": mustMarshalJSON(t, []map[string]any{{
			"id": uuid.NewString(), "owner_user_id": sourceUserID, "name": "place", "place_kind": "custom",
			"geom": map[string]any{"type": "Point", "coordinates": []any{9.5, 46.5}}, "visibility": "public", "origin_key": "manual",
		}})},
	})
	changeZone := func() error {
		return pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout = '200ms'`); err != nil {
				return err
			}
			_, err := database.ChangePrivacyZonesTx(t.Context(), tx, userID, func(pgx.Tx) error { return nil })
			return err
		})
	}
	written := false
	_, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID, OnProgress: func(e ProgressEvent) {
		if e.Table != "target_places" || written {
			return
		}
		written = true
		err := changeZone()
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
			t.Errorf("zone change while places are written: %v, want it to wait", err)
		}
	}})
	if err != nil || !written {
		t.Fatalf("RunImport: %v, places written: %t", err, written)
	}
	if err := changeZone(); err != nil {
		t.Errorf("zone change after the import: %v", err)
	}
}
