package workshop

import (
	"cmp"
	"fmt"
	"time"
)

// All references are checked against the effective request. A correction
// can remove a service and decide the fate of its charge together.
func (p *Projection) replayCare() error {
	var legacy LegacyEvidence
	var at time.Time
	if p.Legacy != nil {
		legacy, at = p.Legacy.Evidence, p.Legacy.At
		legacy.Costs = ApplyLegacyCostDefaults(legacy.Costs, p.Legacy.CostDefaults)
	}
	// Legacy booking dates are calendar dates, not instants: place them in
	// the current workshop zone, so they keep their day after a zone change.
	// Legacy maintenance keeps the zone of the takeover (LegacyServices.Zone).
	zone := cmp.Or(p.Zone, legacy.Services.Zone, "UTC")
	services, err := buildServices(p.journal, legacy.Services, at, zone, p.Assembly.Events, nil)
	if err != nil {
		return err
	}
	if services.zone, err = LoadZone(p.Zone); err != nil {
		return err
	}
	costs, err := buildCosts(p.journal, legacy.Costs, zone, services, legacy.Services.Events...)
	if err != nil {
		return err
	}
	billed := map[string]bool{}
	for _, event := range p.Assembly.Events {
		if err = costs.ValidateWork(event.PartID, event.PurchaseGearID, event.FundingPostingID, event.PostingIDs, event.At); err != nil {
			return contradiction(err, entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
		}
		for _, id := range event.PostingIDs {
			if billed[id] {
				return contradiction(fmt.Errorf("work posting used twice"), entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
			}
			billed[id] = true
		}
	}
	p.Services, p.Costs = services, costs
	return nil
}
