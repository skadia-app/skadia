package database

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var workshopProposalNamespace = uuid.MustParse("0f6bb8f4-4c0a-4a55-9d53-0f8d3c0f7f1e")

// proposeComponent keeps an imported part as a proposal for the gear. It is
// neither mounted nor in stock until it is confirmed with a type. create.ID
// identifies the imported row.
func proposeComponent(ctx context.Context, q Querier, userID, gearID string, create *model.GearComponentCreate) error {
	tag, err := q.Exec(ctx, `INSERT INTO gear_components(id,user_id,gear_id,name,type,brand,model,status,review_status)
 SELECT $1,g.user_id,g.id,$4,$5,$6,$7,'stored','pending_review' FROM gear g
 WHERE g.id=$3 AND g.user_id=$2 AND g.`+workshop.ConfirmedSQL, create.ID, userID, gearID, create.Name, create.Type, create.Brand, create.Model)
	if err != nil {
		return fmt.Errorf("propose component: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrGearNotFound
	}
	return nil
}
