package database

import (
	"context"
	"maps"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Only project changed versions. A backdated correction before a later edit
// must leave the later metadata in place. Undo can reveal a legacy snapshot.
func (s *workshopSnapshot) projectEdits(ctx context.Context, tx pgx.Tx, after workshop.Projection) error {
	before := maps.Clone(s.projection.Identities)
	if s.takeover == nil && after.Legacy != nil {
		before = map[workshop.Target]*workshop.Identity{}
		for i := range after.Legacy.Inventory {
			v := &after.Legacy.Inventory[i]
			before[v.Definition.Target] = v
		}
	}
	for i := range s.registrations {
		v := &s.registrations[i]
		before[v.Definition.Target] = v
	}
	batch := &pgx.Batch{}
	for _, item := range s.items {
		target := item.Target
		identity := after.Identities[target]
		if identity == nil || reflect.DeepEqual(identity, before[target]) {
			continue
		}
		switch target.Kind {
		case workshop.GearTarget:
			batch.Queue(`UPDATE gear SET (`+gearIdentityColumns+`)=(`+gearIdentityValues+`),
 garmin_type_settled=`+garminTypeSettledSQL(`(type,scope,modifiers) IS DISTINCT FROM ($4,$5,$13)`)+`
 WHERE user_id=$1 AND id=$2`,
				gearIdentityArgs(s.owner, target, identity.IdentityInput)...)
		case workshop.PartTarget:
			batch.Queue(`UPDATE gear_components SET (`+partIdentityColumns+`)=(`+partIdentityValues+`) WHERE user_id=$1 AND id=$2`,
				partIdentityArgs(s.owner, target, identity.IdentityInput)...)
		}
	}
	if batch.Len() == 0 {
		return nil
	}
	return execEachOne(ctx, tx, batch)
}
