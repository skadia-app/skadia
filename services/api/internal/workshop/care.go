package workshop

import (
	"cmp"
	"fmt"
	"time"
)

// All references are checked against the effective request. A correction
// can remove a service and decide the fate of its charge together.
func (p *Projection) replayCare() error {
	zone := cmp.Or(p.Zone, "UTC")
	services, err := buildServices(p.journal, LegacyServices{}, time.Time{}, zone, p.Assembly.Events, nil)
	if err != nil {
		return err
	}
	if services.zone, err = LoadZone(p.Zone); err != nil {
		return err
	}
	costs, err := buildCosts(p.journal, nil, zone, services)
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
