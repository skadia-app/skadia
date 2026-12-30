package workshop

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// CrankExchange describes the occupants of one side of a crankset on
// either side of an instant. Its carrier need not be mounted on a bike.
type CrankExchange struct {
	Old, New DirectSpan
}

// CrankExchanges compares the seats immediately before and after the
// request. Other requests may have placed or removed an arm at the same
// instant. The caller checks that both boundaries belong to its own moves.
func CrankExchanges(t Timeline, at time.Time, first, last int64) []CrankExchange {
	type seat struct{ set, position string }
	leaving := map[seat]DirectSpan{}
	var arriving []DirectSpan
	for _, d := range t.Direct {
		if d.ParentID == "" || !IsBikeArmPosition(d.BikePosition) {
			continue
		}
		if d.End.Equal(at) && d.ContainsOrder(at, first-1) {
			leaving[seat{d.ParentID, d.BikePosition}] = d
		}
		if d.Start.Equal(at) && d.ContainsOrder(at, last) {
			arriving = append(arriving, d)
		}
	}
	var exchanges []CrankExchange
	for _, d := range arriving {
		if old, ok := leaving[seat{d.ParentID, d.BikePosition}]; ok && old.PartID != d.PartID {
			exchanges = append(exchanges, CrankExchange{old, d})
		}
	}
	return exchanges
}

// IsCrankMeter restricts additional placement rules to meters on the crank.
func IsCrankMeter(r catalog.Registry, part, holder AssemblyDefinition) bool {
	family := BikePart(r, holder)
	return (family == BikeCrank || family == BikeArm) && IsPowerMeter(r, part)
}

func (p Projection) crankMeter(r catalog.Registry, d DirectSpan, at time.Time) bool {
	return IsCrankMeter(r, p.DefinitionAt(Target{PartTarget, d.PartID}, at), p.DefinitionAt(directParent(d.ParentID, d.GearID), at))
}

// A captured arm never predates the placement rules. Cranksets can.
func (p Projection) meterOnArm(r catalog.Registry, d DirectSpan, at time.Time) bool {
	return d.ParentID != "" && BikePart(r, p.DefinitionAt(Target{PartTarget, d.ParentID}, at)) == BikeArm &&
		IsPowerMeter(r, p.DefinitionAt(Target{PartTarget, d.PartID}, at))
}
