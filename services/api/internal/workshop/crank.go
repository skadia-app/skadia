package workshop

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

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
