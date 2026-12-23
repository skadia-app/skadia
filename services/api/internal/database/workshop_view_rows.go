package database

import (
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func workshopGear(id string) workshop.Target {
	return workshop.Target{Kind: workshop.GearTarget, ID: id}
}
