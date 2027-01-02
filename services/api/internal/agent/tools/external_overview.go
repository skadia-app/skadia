package tools

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
)

// AccessOverview is what a program outside of Skadia learns about its access
// before the first call.
type AccessOverview struct {
	// Today is the day in Zone, the time zone of the account.
	Today time.Time
	Zone  string
	// Disabled are the data areas the access may not read.
	Disabled []agent.ReadScope
	// Changeable are the data areas the access may change.
	Changeable []agent.ReadScope
}

// Overview describes an access with the rights that are stored now. Without
// them there is nothing to describe.
func (g *Gateway) Overview(ctx context.Context, userID string, access agent.AccessRef) (AccessOverview, error) {
	ctx, err := g.account(ctx, userID)
	if err != nil {
		return AccessOverview{}, err
	}
	rights, err := g.rights(ctx, userID, access)
	if err != nil {
		return AccessOverview{}, err
	}
	zone, err := g.Deps.DB.AccountTimeZone(ctx, userID)
	if err != nil {
		return AccessOverview{}, err
	}
	overview := AccessOverview{Today: calendar.AccountDay(time.Now(), zone), Zone: zone, Disabled: rights.DisabledAreas()}
	for _, area := range rights.ReadableAreas() {
		if rights.CanChange(area) {
			overview.Changeable = append(overview.Changeable, area)
		}
	}
	return overview, nil
}
