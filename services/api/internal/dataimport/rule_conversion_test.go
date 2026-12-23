package dataimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRuleRestoreCannotReintroduceConvertedGear(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner, origin, old := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source)
 VALUES ($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,review_status) VALUES
 ($1,$2,'Chain','bike.chain','bike','converted')`, origin, owner); err != nil {
		t.Fatal(err)
	}
	ids := NewIDMap(uuid.NewString(), owner)
	ids.Set(old, origin)
	// Invalid time would normally keep a disabled copy for later repair.
	row := func() map[string]any {
		return map[string]any{"name": "Inactive", "is_active": false,
			"conditions": json.RawMessage(`[{"field":"time_of_day","op":"eq","value":"invalid"}]`),
			"actions":    json.RawMessage(fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, old))}
	}
	if _, outcome, err := prepareImportedRule(ctx, tx, owner, "", row(), nil, ids, nil); outcome != failed || !errors.Is(err, database.ErrWorkshopTarget) {
		t.Fatalf("import status %v: %v", outcome, err)
	}
	if _, outcome, err := prepareRecommendedRuleReplacement(ctx, tx, owner, uuid.NewString(), row(), ids, nil); outcome != failed || !errors.Is(err, database.ErrWorkshopTarget) {
		t.Fatalf("replacement status %v: %v", outcome, err)
	}
}
