package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Use the same ownership, documentary source and type constraints at both
// preview and confirmation. A reviewed item keeps its UUID and attachments.
// A part an import proposes for a gear has no document; its gear is the source.
const pendingWorkshopProposal = `
 WHERE x.user_id=$1 AND x.id=$2 AND x.review_status='pending_review'
 AND (EXISTS (SELECT FROM gear_documents d WHERE d.user_id=$1 AND d.id=x.source_document_id)`
const pendingWorkshopGear = pendingWorkshopProposal + `) AND x.type=$3`
const recordedPartType = `coalesce(nullif(x.type_key,''),x.type)`
const pendingWorkshopPart = pendingWorkshopProposal + `
 OR x.source_document_id IS NULL AND EXISTS (SELECT FROM gear g WHERE g.user_id=$1 AND g.id=x.gear_id))
 AND ` + recordedPartType + `=$3`

// recordedGearDateSQL is the purchase date a legacy equipment record states.
// It has two: purchased_at is the date entered with the equipment and dates
// its identity; purchase_date came with the price and dates the purchase
// booking, see legacyCostsSQL. Each stands in where the other is missing.
var recordedGearDateSQL = `coalesce(` + knownDateSQL("purchased_at") + `,` + knownDateSQL("purchase_date") + `)`

// recordedGearIdentitySQL and recordedPartIdentitySQL read the identity a
// legacy record states, as workshop.IdentityInput. Every takeover, approval
// and conversion starts from them.
var recordedGearIdentitySQL = `jsonb_build_object('name',name,'typeKey',type,'scope',scope,'subType',sub_type,
 'brand',brand,'model',model,'notes',notes,'weightG',weight_g,'attributes',attributes,
 'purchasedAt',` + recordedGearDateSQL + `,'modifiers',modifiers,
 'applicableSportPredicates',applicable_sport_predicates)`

const recordedPartIdentitySQL = `jsonb_build_object('name',name,'typeKey',coalesce(nullif(type_key,''),type),
 'brand',brand,'model',model,'notes',notes,'weightG',weight_g,'attributes',attributes,
 'purchasedAt',purchase_date,'serialNumber',serial_number,'presetGearTypeKey',preset_gear_type_key)`

func resolveWorkshopIdentity(ctx context.Context, q Querier, owner string, c gear.AccountCatalog, target workshop.Target, input workshop.IdentityInput) (workshop.Identity, error) {
	var source workshopProposalSource
	if input.ApproveProposal {
		proposal, recorded, err := loadWorkshopProposal(ctx, q, owner, c, target, input)
		if err != nil {
			return workshop.Identity{}, err
		}
		input, source = proposal, recorded
		// Confirming evidence must not silently apply newer personal field values.
		c.GearAttributeDefaults = nil
		c.ComponentAttributeDefaults = nil
	}
	item, err := workshop.ResolveIdentity(c, target, input)
	if err != nil {
		return workshop.Identity{}, invalidWorkshop(WorkshopInvalidIdentity, err)
	}
	item.RecordedType, item.PresumedGearID = source.recordedType, source.gearID
	return item, nil
}

// workshopProposalSource holds what the stored proposal states beyond the
// identity: the type as recorded, which can be an older short key or a name
// of the type it resolves to, and the gear named for a part.
type workshopProposalSource struct{ recordedType, gearID string }

// loadWorkshopProposal confirms the recorded type of a document. The account
// chooses the type where the recorded text matches none, or where an import
// proposes the part for a gear.
func loadWorkshopProposal(ctx context.Context, q Querier, owner string, c gear.AccountCatalog, target workshop.Target, input workshop.IdentityInput) (workshop.IdentityInput, workshopProposalSource, error) {
	// Approval records the pending values. Metadata edits are separate changes.
	var original workshop.IdentityInput
	if id, err := uuid.Parse(target.ID); err != nil || id.String() != target.ID || id == uuid.Nil || input.TypeKey == "" {
		return original, workshopProposalSource{}, invalidWorkshop(WorkshopInvalidData, nil)
	}
	source := workshopProposalSource{recordedType: input.TypeKey}
	var query string
	switch target.Kind {
	case workshop.GearTarget:
		query = `SELECT ` + recordedGearIdentitySQL + ` FROM gear x` + pendingWorkshopGear
	case workshop.PartTarget:
		err := q.QueryRow(ctx, `SELECT `+recordedPartType+`,coalesce(x.gear_id::text,'') FROM gear_components x WHERE x.user_id=$1 AND x.id=$2`, owner, target.ID).
			Scan(&source.recordedType, &source.gearID)
		if errors.Is(err, pgx.ErrNoRows) {
			return original, source, ErrWorkshopTarget
		}
		if err != nil {
			return original, source, err
		}
		if key, known := c.ComponentTypeResolver().Resolve(source.recordedType); known && source.gearID == "" && key != input.TypeKey {
			return original, source, ErrWorkshopTarget
		}
		query = `SELECT ` + recordedPartIdentitySQL + ` FROM gear_components x` + pendingWorkshopPart
	default:
		return original, source, invalidWorkshop(WorkshopInvalidData, nil)
	}
	err := q.QueryRow(ctx, query, owner, target.ID, source.recordedType).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return original, source, ErrWorkshopTarget
	}
	if err != nil {
		return original, source, err
	}
	if input.Name != "" && input.Name != original.Name || input.Scope != "" && input.Scope != original.Scope ||
		input.Brand != "" && input.Brand != original.Brand || input.Model != "" && input.Model != original.Model ||
		input.SubType != "" || input.PurchasedAt != "" || input.SerialNumber != "" || input.WeightG != nil ||
		input.Notes != "" || input.PresetGearTypeKey != "" || input.ApplicableSportPredicates != nil ||
		len(input.Attributes) != 0 || len(input.Modifiers) != 0 {
		return original, source, invalidWorkshopf(WorkshopInvalidData, "cannot edit metadata during approval")
	}
	original.TypeKey = input.TypeKey
	original.ApproveProposal = true
	original.Condition = input.Condition
	original.TemplateKey = input.TemplateKey
	original.FreeFields = input.FreeFields
	original.Links = input.Links
	original.PreferredUnits = input.PreferredUnits
	return original, source, nil
}

// insertWorkshopIdentities runs inside the caller's validated workshop write.
// New parts start in storage. The projection installs them only after the
// complete batch is recorded. The owner-scoped allocator assigns part numbers.
func insertWorkshopIdentities(ctx context.Context, tx pgx.Tx, owner string, identities []workshop.Identity) error {
	if len(identities) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, i := range identities {
		target := i.Definition.Target
		if target.ID == "" || i.TypeKey == "" || i.TypeKey != i.Definition.TypeKey {
			return invalidWorkshop(WorkshopInvalidData, nil)
		}
		switch target.Kind {
		case workshop.GearTarget:
			if i.ApproveProposal {
				batch.Queue(`UPDATE gear x SET review_status='confirmed'`+pendingWorkshopGear, owner, target.ID, i.TypeKey)
				continue
			}
			batch.Queue(`INSERT INTO gear(user_id,id,`+gearIdentityColumns+`,currency)
 VALUES($1,$2,`+gearIdentityValues+`,(SELECT currency FROM users WHERE id=$1))`, gearIdentityArgs(owner, target, i.IdentityInput)...)
		case workshop.PartTarget:
			if i.ApproveProposal {
				// The recorded text stays in type; type_key holds the confirmed type.
				batch.Queue(`UPDATE gear_components x SET review_status='confirmed',type_key=$4`+pendingWorkshopPart,
					owner, target.ID, cmp.Or(i.RecordedType, i.TypeKey), i.TypeKey)
				continue
			}
			batch.Queue(`INSERT INTO gear_components(user_id,id,`+partIdentityColumns+`,status)
 VALUES($1,$2,`+partIdentityValues+`,'stored')`, partIdentityArgs(owner, target, i.IdentityInput)...)
		default:
			return invalidWorkshop(WorkshopInvalidData, nil)
		}
	}
	return execEachOne(ctx, tx, batch)
}

// The recorded fields of an identity, as a new row and an edit write them.
const (
	gearIdentityColumns = `name,type,scope,sub_type,brand,model,purchased_at,applicable_sport_predicates,notes,attributes,modifiers,weight_g`
	gearIdentityValues  = `$3,$4,$5,nullif($6,''),nullif($7,''),nullif($8,''),nullif($9,'')::date,$10,nullif($11,''),$12,$13,$14`
	partIdentityColumns = `name,type,type_key,preset_gear_type_key,brand,model,purchase_date,notes,attributes,weight_g,serial_number`
	partIdentityValues  = `$3,$4,$4,nullif($5,''),nullif($6,''),nullif($7,''),nullif($8,'')::date,nullif($9,''),$10,$11,nullif($12,'')`
)

func gearIdentityArgs(owner string, target workshop.Target, i workshop.IdentityInput) []any {
	if i.Modifiers == nil {
		i.Modifiers = map[string]any{}
	}
	return []any{owner, target.ID, i.Name, i.TypeKey, i.Scope, i.SubType, i.Brand, i.Model, i.PurchasedAt,
		i.ApplicableSportPredicates, i.Notes, i.RecordAttributes(target), i.Modifiers, i.WeightG}
}

func partIdentityArgs(owner string, target workshop.Target, i workshop.IdentityInput) []any {
	return []any{owner, target.ID, i.Name, i.TypeKey, i.PresetGearTypeKey, i.Brand, i.Model, i.PurchasedAt,
		i.Notes, i.RecordAttributes(target), i.WeightG, i.SerialNumber}
}

// execEachOne runs statements that each have to change exactly one row.
func execEachOne(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) error {
	results := tx.SendBatch(ctx, batch)
	defer results.Close()
	for range batch.Len() {
		tag, err := results.Exec()
		if err != nil {
			return fmt.Errorf("write workshop identity: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkshopTarget
		}
	}
	return results.Close()
}
