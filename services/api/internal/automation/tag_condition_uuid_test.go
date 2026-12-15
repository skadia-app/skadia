package automation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func insertTagConditionActivity(t *testing.T, db *database.DB, ctx context.Context, userID, sportType string) string {
	t.Helper()
	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType: sportType,
		StartedAt: time.Now().UTC().Truncate(time.Second),
		EndedAt:   time.Now().UTC().Truncate(time.Second).Add(30 * time.Minute),
		FileHash:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	return act.ID
}

func TestTagConditionInputsAfterRename(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertAutomationTestUser(t, db, ctx)

	condTag, err := db.CreateTag(ctx, userID, "BeforeRename", "#22C55E", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag condTag: %v", err)
	}
	actID := insertTagConditionActivity(t, db, ctx, userID, "running")
	if _, err := db.AssignActivitiesToTag(ctx, condTag.ID, userID, []string{actID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}

	if _, err := db.UpdateTag(ctx, condTag.ID, userID, "AfterRename", "#22C55E", "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
		t.Fatalf("UpdateTag rename: %v", err)
	}

	input, err := db.GetOwnedRuleInput(ctx, userID, actID)
	if err != nil {
		t.Fatalf("GetOwnedRuleInput: %v", err)
	}
	tagIDs, _ := input["tag_ids"].([]string)
	tagNames, _ := input["tags"].([]string)
	if len(tagIDs) != 1 || tagIDs[0] != strings.ToLower(condTag.ID) {
		t.Fatalf("tag_ids = %#v, want [%s]", tagIDs, strings.ToLower(condTag.ID))
	}
	if len(tagNames) != 1 || tagNames[0] != "AfterRename" {
		t.Fatalf("tags = %#v, want [AfterRename]", tagNames)
	}

}
