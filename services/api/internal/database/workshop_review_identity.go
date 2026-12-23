package database

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Seed a new part from its owned equipment record. The original remains
// the purchase origin. Sport selectors and gear modifiers describe the
// former equipment role and have no counterpart on an individual part.
func workshopConversionIdentityInput(ctx context.Context, q Querier, owner, sourceID string) (workshop.IdentityInput, error) {
	var in workshop.IdentityInput
	err := q.QueryRow(ctx, `SELECT `+recordedGearIdentitySQL+` FROM gear WHERE user_id=$1 AND id=$2 AND `+workshop.ConfirmedSQL, owner, sourceID).Scan(&in)
	if errors.Is(err, pgx.ErrNoRows) {
		return in, ErrWorkshopTarget
	}
	if err != nil {
		return in, err
	}
	in.Condition, in.Scope, in.SubType, in.Modifiers, in.ApplicableSportPredicates = "used", "", "", nil, nil
	if err := in.NormalizeSerial(); err != nil {
		return in, invalidWorkshop(WorkshopInvalidIdentity, err)
	}
	return in, nil
}
