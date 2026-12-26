package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// ImportedEquipment is one row of an equipment export that states no ID.
// Source holds the values that identify the row in the export.
type ImportedEquipment struct {
	Source             []string
	Name, Brand, Model string
	// Type is the type of a part. KnownType means that the catalog has it;
	// otherwise it is the text of the export.
	Type      string
	KnownType bool
}

func (e ImportedEquipment) description() [3]string { return [3]string{e.Name, e.Brand, e.Model} }

// ImportMatch names the record an imported row stands for.
type ImportMatch struct {
	// SourceID is derived from the row. A record created for the row receives
	// it, so that a repeated import finds the record again whatever became
	// of it. The n-th of several identical rows has its own ID.
	SourceID string
	// ID is the existing record; empty if there is none or no single one.
	ID string
	// Created means that the import has just created the record.
	Created bool
	// Candidates are possible matches, including a single record shared by competing rows.
	Candidates []string
	// Converted means that a matching record became something else, so
	// nothing can be assigned to it.
	Converted bool
	// Type and Review describe the existing record. Unproven means that the
	// place of an existing part still has to be confirmed.
	Type     string
	Review   string
	Unproven bool
	// Similar means that a record no row stands for could be this item with
	// another description. Nothing proves it, so both are kept apart.
	Similar bool
}

// Open reports whether the account has to decide what the row stands for.
func (m ImportMatch) Open() bool { return m.Converted || len(m.Candidates) > 0 }

type importedRecord struct {
	id, name, brand, model string
	typeKey, review        string
	mergedInto             string
	unproven               bool
	gears                  map[string]bool
}

func (r importedRecord) converted() bool { return r.review == workshop.ReviewConverted }

// matchImportedRows finds the records of imported rows. A row stands for the
// record created from it, or else for a record with the same name, brand and
// model. A record that only shares the name is another one, unless an earlier
// import is known to have created a record of this name: then it was edited
// since. here limits records without a link to the row; imported tells about
// earlier imports.
func matchImportedRows(userID string, rows []ImportedEquipment, records []importedRecord, here func(importedRecord) bool, imported func(name string) bool) []ImportMatch {
	out := make([]ImportMatch, len(rows))
	byID := make(map[string]importedRecord, len(records))
	for _, r := range records {
		byID[r.id] = r
	}
	// An alias can match by its old description or source ID, but only
	// the surviving record counts towards the number of copies.
	targetID := func(r importedRecord) string {
		if !r.converted() {
			return r.id
		}
		return byID[r.mergedInto].id
	}
	settle := func(m *ImportMatch, r importedRecord) {
		m.ID, m.Type, m.Review, m.Unproven = r.id, r.typeKey, r.review, r.unproven
	}

	// Reserve all source matches before matching any row by description.
	claimed := map[string]bool{}
	claimedAs := map[string][][3]string{}
	occurrences := map[string]int{}
	names := map[string]int{}
	groups := map[[3]string]*importGroup{}
	for i, row := range rows {
		key := strings.Join(row.Source, "\x00")
		out[i].SourceID = importedRowID(userID, row.Source, occurrences[key])
		occurrences[key]++
		names[row.Name]++
		if r, ok := byID[out[i].SourceID]; ok {
			if id := targetID(r); id != "" {
				claimed[id] = true
				claimedAs[id] = append(claimedAs[id], row.description())
				settle(&out[i], byID[id])
			} else {
				claimed[r.id] = true
				out[i].Converted = true
			}
			continue
		}
		d := row.description()
		if groups[d] == nil {
			groups[d] = &importGroup{}
		}
		groups[d].rows = append(groups[d].rows, i)
	}

	// Collect every description before reserving any more targets. An alias
	// can make the same target a candidate under two different descriptions.
	collect := func(g *importGroup, same func(importedRecord) bool) {
		for _, r := range records {
			if claimed[r.id] || !here(r) || !same(r) {
				continue
			}
			if id := targetID(r); id == "" {
				g.lost = true
			} else if !claimed[id] {
				g.targets = append(g.targets, id)
			}
		}
		slices.Sort(g.targets)
		g.targets = slices.Compact(g.targets)
	}
	for d, g := range groups {
		same := func(r importedRecord) bool { return [3]string{r.name, r.brand, r.model} == d }
		collect(g, same)
		if len(g.targets) == 0 && !g.lost {
			// The export still lists an item that was merged into one with
			// its own row. Creating it again would undo the merge.
			for _, r := range records {
				if id := targetID(r); r.converted() && here(r) && same(r) && claimed[id] && !slices.Contains(claimedAs[id], d) {
					g.merged = append(g.merged, id)
				}
			}
			slices.Sort(g.merged)
			g.merged = slices.Compact(g.merged)
		}
		if len(g.targets) == 0 && !g.lost && len(g.merged) == 0 && names[d[0]] == 1 && imported(d[0]) {
			collect(g, func(r importedRecord) bool { return r.name == d[0] })
		}
	}

	fixed := definiteImportTargets(groups)
	for _, g := range groups {
		slices.SortStableFunc(g.rows, func(i, j int) int { return slices.Compare(rows[i].Source, rows[j].Source) })
		open := g.merged
		for _, id := range g.targets {
			claimed[id] = true
			switch fixed[id] {
			case g:
				settle(&out[g.rows[0]], byID[id])
				g.rows = g.rows[1:]
			case nil:
				open = append(open, id)
			}
		}
		for _, i := range g.rows {
			out[i].Candidates, out[i].Converted = open, g.lost
		}
	}
	for i, row := range rows {
		out[i].Similar = out[i].ID == "" && !out[i].Open() && slices.ContainsFunc(records, func(r importedRecord) bool {
			return !claimed[r.id] && !r.converted() && here(r) && (r.name == row.Name || row.Type != "" && r.typeKey == row.Type)
		})
	}
	return out
}

// Rows with the same description are interchangeable. Each surviving
// target can fill one row, even when several aliases led to it.
type importGroup struct {
	rows    []int
	targets []string
	merged  []string // Targets that only rows of other descriptions already stand for.
	lost    bool
}

// definiteImportTargets keeps only assignments shared by every matching
// that accounts for as many existing items as possible. Removing such an
// assignment necessarily reduces the number of matches.
func definiteImportTargets(groups map[[3]string]*importGroup) map[string]*importGroup {
	uses := map[string]int{}
	for _, g := range groups {
		if !g.lost {
			for _, id := range g.targets {
				uses[id]++
			}
		}
	}
	fixed := map[string]*importGroup{}
	var competing []*importGroup
	for _, g := range groups {
		if g.lost {
			continue // A missing destination always needs a decision.
		}
		if slices.ContainsFunc(g.targets, func(id string) bool { return uses[id] > 1 }) {
			competing = append(competing, g)
		} else if len(g.targets) <= len(g.rows) {
			for _, id := range g.targets {
				fixed[id] = g
			}
		}
	}
	best := matchCompetingImports(competing, nil, "")
	for id, g := range best {
		if len(matchCompetingImports(competing, g, id)) < len(best) {
			fixed[id] = g
		}
	}
	return fixed
}

// matchCompetingImports finds a maximum matching without one group-target
// pair. A row can take an occupied target if its owner can move elsewhere.
func matchCompetingImports(groups []*importGroup, omit *importGroup, target string) map[string]*importGroup {
	owner := map[string]*importGroup{}
	var place func(*importGroup, map[*importGroup]bool) bool
	place = func(g *importGroup, seen map[*importGroup]bool) bool {
		if seen[g] {
			return false
		}
		seen[g] = true
		for _, id := range g.targets {
			if g == omit && id == target {
				continue
			}
			if owner[id] == nil || place(owner[id], seen) {
				owner[id] = g
				return true
			}
		}
		return false
	}
	for _, g := range groups {
		for range g.rows {
			if !place(g, map[*importGroup]bool{}) {
				break
			}
		}
	}
	return owner
}

func importedRowID(userID string, source []string, occurrence int) string {
	if occurrence > 0 {
		source = append(slices.Clone(source), strconv.Itoa(occurrence))
	}
	return uuid.NewSHA1(workshopProposalNamespace, []byte(userID+"\x00"+strings.Join(source, "\x00"))).String()
}

// MatchImportedGear finds the gear of a scope that the rows of an export
// from platform stand for. It changes nothing.
func (db *DB) MatchImportedGear(ctx context.Context, userID, platform, scope string, rows []ImportedEquipment) ([]ImportMatch, error) {
	records, err := db.importedGearRecords(ctx, userID)
	if err != nil {
		return nil, err
	}
	result, err := db.Pool.Query(ctx, `SELECT DISTINCT filename FROM import_log
 WHERE user_id=$1 AND source_platform=$2 AND import_type=$3 AND status='completed'`, userID, platform, model.ImportTypeGear)
	if err != nil {
		return nil, fmt.Errorf("read earlier gear imports: %w", err)
	}
	names, err := pgx.CollectRows(result, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read earlier gear imports: %w", err)
	}
	return matchImportedRows(userID, rows, records, func(r importedRecord) bool { return r.gears[scope] },
		func(name string) bool { return slices.Contains(names, name) }), nil
}

// importedGearRecords lists the account's gear without unconfirmed
// proposals. The gears of a record hold its scope here.
func (db *DB) importedGearRecords(ctx context.Context, userID string) ([]importedRecord, error) {
	rows, err := db.Pool.Query(ctx, `SELECT g.id::text,g.name,coalesce(g.brand,''),coalesce(g.model,''),g.type,g.scope,g.review_status,
 coalesce((SELECT op.payload#>>'{merge,primaryId}' FROM workshop_operations op
  WHERE op.user_id=g.user_id AND op.target_kind='gear' AND op.target_id=g.id AND op.kind='merge' LIMIT 1),'')
 FROM gear g WHERE g.user_id=$1 AND g.review_status<>'pending_review' ORDER BY g.created_at,g.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read gear for import: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (importedRecord, error) {
		var r importedRecord
		var scope string
		err := row.Scan(&r.id, &r.name, &r.brand, &r.model, &r.typeKey, &scope, &r.review, &r.mergedInto)
		r.gears = map[string]bool{scope: true}
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read gear for import: %w", err)
	}
	return records, nil
}

// ImportParts finds the parts that the rows of an export stand for at the gear
// and records the missing ones. The export dates no mount, so on an account kept
// in the workshop a new part is unproven at the gear: neither mounted nor free
// until its place is confirmed. A part of unknown type stays a proposal there
// until the account chooses one. Existing parts stay as they are.
//
// Matching and recording happen together under the workshop lock, so that
// another import of the same file finds the parts of this one. After an error
// nothing is recorded.
func (db *DB) ImportParts(ctx context.Context, userID, gearID string, rows []ImportedEquipment) ([]ImportMatch, error) {
	var matches []ImportMatch
	// create matches the rows and records the missing ones by add.
	create := func(ctx context.Context, tx pgx.Tx, add func(*model.GearComponentCreate) error) error {
		records, err := importedPartRecords(ctx, tx, userID)
		if err != nil {
			return err
		}
		matches = matchImportedRows(userID, rows, records, func(r importedRecord) bool { return r.gears[gearID] }, func(string) bool { return false })
		for i, row := range rows {
			if m := &matches[i]; m.ID == "" && !m.Open() {
				m.ID, m.Created = m.SourceID, true
				if err := add(&model.GearComponentCreate{ID: m.ID, Name: row.Name, Type: row.Type, Brand: nilIfEmpty(row.Brand), Model: nilIfEmpty(row.Model)}); err != nil {
					return fmt.Errorf("record imported part %d: %w", i+1, err)
				}
			}
		}
		return nil
	}
	err := translateWorkshopWrite(ctx, db, userID, func() error {
		return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
			if err := lockWorkshop(ctx, tx, userID); err != nil {
				return err
			}
			if err := RequireLegacyWorkshopTx(ctx, tx, userID); err != nil {
				return err
			}
			if owned, err := lockGear(ctx, tx, userID, []string{gearID}); err != nil {
				return fmt.Errorf("lock gear of imported parts: %w", err)
			} else if len(owned) != 1 {
				return ErrGearNotFound
			}
			return create(ctx, tx, func(part *model.GearComponentCreate) error {
				_, err := CreateComponentTx(ctx, tx, gearID, part)
				return err
			})
		})
	}, func() error {
		_, err := db.commitWorkshopCompatWith(ctx, userID, nil, workshopCommit{
			prepare: func(ctx context.Context, tx pgx.Tx) error {
				return create(ctx, tx, func(part *model.GearComponentCreate) error { return proposeComponent(ctx, tx, userID, gearID, part) })
			},
			derive: func(context.Context, pgx.Tx, *workshopSnapshot) ([]WorkshopChange, error) {
				var changes []WorkshopChange
				at := time.Now().UTC()
				for i, m := range matches {
					if !m.Created || !rows[i].KnownType {
						continue
					}
					change, err := workshopIdentityChange("approve", WorkshopRef{Kind: workshop.PartTarget, ID: m.ID}, at, int64(len(changes)),
						workshop.IdentityInput{TypeKey: rows[i].Type, Condition: "used", ApproveProposal: true})
					if err != nil {
						return nil, err
					}
					changes = append(changes, change)
				}
				return changes, nil
			},
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

// importedPartRecords lists the account's parts with every gear they were
// ever recorded at. A part taken off or retired since is still the same one.
func importedPartRecords(ctx context.Context, q Querier, userID string) ([]importedRecord, error) {
	rows, err := q.Query(ctx, `SELECT id::text,name,coalesce(brand,''),coalesce(model,''),coalesce(nullif(type_key,''),type),review_status,coalesce(gear_id::text,'')
 FROM gear_components WHERE user_id=$1 ORDER BY part_number,id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read parts for import: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (importedRecord, error) {
		var r importedRecord
		var gearID string
		err := row.Scan(&r.id, &r.name, &r.brand, &r.model, &r.typeKey, &r.review, &gearID)
		r.gears = map[string]bool{gearID: true}
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read parts for import: %w", err)
	}
	on, err := workshopActive(ctx, q, userID)
	if err != nil || !on {
		return records, err
	}
	s, err := loadWorkshopEvidence(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("read part history for import: %w", err)
	}
	p := s.projection
	gears := p.RecordedGears()
	now := time.Now()
	for i, r := range records {
		for _, id := range gears[r.id] {
			records[i].gears[id] = true
		}
		target := workshopPart(r.id)
		records[i].mergedInto = p.Merges[target].ID
		records[i].unproven = p.Lifecycle.At(target, now).State == workshop.StatusUnknown
	}
	return records, nil
}
