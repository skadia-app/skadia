package database

import (
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func rotationMembers(g *model.ChainRotationGroup) (ids []string, active string) {
	for _, m := range g.Members {
		ids = append(ids, m.ComponentID)
		if m.IsActive {
			active = m.ComponentID
		}
	}
	return ids, active
}
