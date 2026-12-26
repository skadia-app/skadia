package dataimport

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRestoreOwnMapLayerAfterExplicitLegacyID(t *testing.T) {
	pool := testdb.OpenOwn(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	// A transaction-local table and sequence reproduce an old explicit-ID
	// restore without changing the shared table or resetting any live sequence.
	if _, err := tx.Exec(t.Context(), `CREATE TEMP TABLE user_map_layers(
  id BIGSERIAL PRIMARY KEY,user_id UUID NOT NULL,role TEXT NOT NULL,
  name TEXT NOT NULL,source_kind TEXT NOT NULL,url_template TEXT NOT NULL
 ) ON COMMIT DROP;
 CREATE UNIQUE INDEX ON user_map_layers(user_id,lower(name));`); err != nil {
		t.Fatal(err)
	}
	owner, target := uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(t.Context(), `INSERT INTO user_map_layers(id,user_id,role,name,source_kind,url_template)
 VALUES(1,$1,'base','Existing other account base','raster_tiles','https://203.0.113.10/old/{z}/{x}/{y}.png')`, owner); err != nil {
		t.Fatal(err)
	}
	spec := tableSpec{Name: "user_map_layers", PKField: "id", Conflict: cmMergeID, NaturalKey: []string{"name"}}
	cols := []string{"id", "user_id", "role", "name", "source_kind", "url_template"}
	targetCols := []targetColumn{{Name: "id", UDTName: "int8"}, {Name: "user_id", UDTName: "uuid"}, {Name: "role", UDTName: "text"}, {Name: "name", UDTName: "text"}, {Name: "source_kind", UDTName: "text"}, {Name: "url_template", UDTName: "text"}}
	row := map[string]any{"id": float64(17), "user_id": target, "role": "base", "name": "Restored base", "source_kind": "raster_tiles", "url_template": "https://203.0.113.10/new/{z}/{x}/{y}.png"}
	if _, err := tx.Exec(t.Context(), "SAVEPOINT import_row"); err != nil {
		t.Fatal(err)
	}
	res, id, err := newEngine(pool).insertUserMapLayer(t.Context(), tx, spec, row, target, cols, nil, targetCols)
	if err != nil || res != inserted || id != 2 {
		t.Fatalf("allocation result=%v id=%d err=%v", res, id, err)
	}
	if err := finishImportRowSavepoint(t.Context(), tx, spec.Name, 0, res, err); err != nil {
		t.Fatal(err)
	}
	state := newRestoredMapViewport(&model.MapViewport{Center: [2]float64{10, 20}, Zoom: 5.5, ViewMode: "tracks", BaseStyle: "user-base-17"})
	state.record(float64(17), "base", id)
	if state.targetID != id || state.ambiguous {
		t.Fatal("selected layer was not mapped to the new target identity")
	}
	var gotOwner, name, address string
	if err := tx.QueryRow(t.Context(), `SELECT user_id::text,name,url_template FROM user_map_layers WHERE id=1`).Scan(&gotOwner, &name, &address); err != nil {
		t.Fatal(err)
	}
	if gotOwner != owner || name != "Existing other account base" || address != "https://203.0.113.10/old/{z}/{x}/{y}.png" {
		t.Fatal("legacy row changed")
	}
	var gotTarget string
	var count int
	if err := tx.QueryRow(t.Context(), `SELECT user_id::text FROM user_map_layers WHERE id=$1`, id).Scan(&gotTarget); err != nil || gotTarget != target {
		t.Fatal("new layer has wrong owner")
	}
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM user_map_layers`).Scan(&count); err != nil || count != 2 {
		t.Fatal("unexpected layer count")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var removed bool
	if err := conn.QueryRow(t.Context(), `SELECT to_regclass('pg_temp.user_map_layers') IS NULL`).Scan(&removed); err != nil || !removed {
		t.Fatal("rolled-back isolated layer fixture remains")
	}
}
