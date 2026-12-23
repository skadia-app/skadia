package database

import (
	"context"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// MergeUsage is the usage of one record or of the merged item.
type MergeUsage struct {
	Totals     map[workshop.Metric]workshop.Counter `json:"totals"`
	LastUsedAt *time.Time                           `json:"lastUsedAt,omitempty"`
}

// gearUsage counts the recorded activities of one item. An activity with
// several roles of the item counts once.
func gearUsage(ctx context.Context, q Querier, userID, gearID string) (MergeUsage, error) {
	rows, err := loadWorkshopAssignments(ctx, q, userID, []string{gearID})
	if err != nil {
		return MergeUsage{}, err
	}
	uses, err := workshop.ResolveUsage(rows, nil)
	if err != nil {
		return MergeUsage{}, fmt.Errorf("resolve gear usage: %w", err)
	}
	target := workshopGear(gearID)
	totals, err := workshop.NewUsageIndex(uses, time.UTC).Counters(workshop.CounterQuery{Target: target, Mode: workshop.Lifetime})
	if err != nil {
		return MergeUsage{}, fmt.Errorf("calculate gear totals: %w", err)
	}
	// The local days need the zone of the workshop account; the stored totals
	// compared here have no counterpart for them.
	delete(totals, workshop.UseDays)
	return MergeUsage{Totals: totals, LastUsedAt: lastUse(uses, target)}, nil
}

func lastUse(uses []workshop.Use, target workshop.Target) *time.Time {
	var last *time.Time
	for _, u := range uses {
		if u.Target == target && (last == nil || u.StartedAt.After(*last)) {
			last = &u.StartedAt
		}
	}
	return last
}
