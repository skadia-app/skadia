package dataimport

import (
	"testing"

	"github.com/google/uuid"
)

func TestWorkshopRestoreIdentity(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	owner, source := createTestUser(t, pool), uuid.NewString()
	first, second, child := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Tour','bike','bike')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Chain','chain','stored')`, owner); err != nil {
		t.Fatal(err)
	}
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{
			{"id": first, "name": "Tour", "type": "bike", "user_id": source},
			{"id": second, "name": "Tour", "type": "bike", "user_id": source},
		},
		extraFiles: map[string][]byte{
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": child, "user_id": source, "gear_id": first, "type": "chain", "name": "Chain", "part_number": 1},
				{"id": uuid.NewString(), "user_id": source, "gear_id": second, "type": "chain", "name": "Chain", "part_number": 2},
			}),
			"data/gear_service_events.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "component_id": child, "cost": 15},
			}),
		},
	})
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: owner})
		if err != nil {
			t.Fatal(err)
		}
		var bikes, parts, services, parents int
		err = pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gear WHERE user_id=$1 AND name LIKE 'Tour%'),count(distinct c.id),count(s.id),count(distinct c.gear_id)
 FROM gear_components c LEFT JOIN gear_service_events s ON s.component_id=c.id WHERE c.user_id=$1`, owner).Scan(&bikes, &parts, &services, &parents)
		if err != nil || result.EntitiesFailed != 0 || bikes != 3 || parts != 3 || services != 1 || parents != 2 {
			t.Fatalf("restore %d: got %d bikes, %d parts, %d services, %d parents: %v, %v", attempt, bikes, parts, services, parents, err, result.Errors)
		}
		if attempt == 1 {
			if _, err := pool.Exec(ctx, `UPDATE gear SET name='Tour renamed' WHERE id IN (SELECT gear_id FROM gear_components WHERE user_id=$1)`, owner); err != nil {
				t.Fatal(err)
			}
		}
	}
}
