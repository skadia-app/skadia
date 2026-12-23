package strava

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// sourceGear is one row of bikes.csv or shoes.csv with the gear it stands for.
type sourceGear struct {
	name, brand, model, sports string
	displayName                string
	match                      database.ImportMatch
}

// gearFile describes the export file of one kind of gear.
type gearFile struct {
	file, scope                            string
	nameCol, brandCol, modelCol, sportsCol string
}

var gearFiles = []gearFile{
	{"bikes.csv", "bike", "Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"},
	{"shoes.csv", "shoes", "Schuhname", "Schuhmarke", "Schuhmodell", "Schuh-Standardsportarten"},
}

const partsFile = "components.csv"

// gearColumns names the columns of each file that its rows cannot do without.
// Any other column may be missing and then reads as empty.
var gearColumns = map[string][][]string{
	gearFiles[0].file: {{gearFiles[0].nameCol}},
	gearFiles[1].file: {{gearFiles[1].nameCol}},
	partsFile:         {{"Fahrradname"}, {"Komponentenart"}},
}

// exportRows reads a file with its header. An export without this kind of
// item has no such file. A file without a required column is an error.
func exportRows(src ExportSource, file string) ([][]string, error) {
	rows, err := src.ReadCSV(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || len(rows) < 2 {
		return rows, err
	}
	if err := requireColumns(rows[0], gearColumns[file]); err != nil {
		return nil, err
	}
	return rows, nil
}

// matchSourceGear finds the records the gear of one file stands for.
func matchSourceGear(ctx context.Context, db *database.DB, userID string, f gearFile, rows [][]string) ([]sourceGear, error) {
	if len(rows) < 2 {
		return nil, nil
	}
	hdr := CSVHeader(rows[0])
	gears := make([]sourceGear, 0, len(rows)-1)
	imported := make([]database.ImportedEquipment, 0, len(rows)-1)
	for _, row := range rows[1:] {
		g := sourceGear{name: hdrVal(row, hdr, f.nameCol), brand: hdrVal(row, hdr, f.brandCol),
			model: hdrVal(row, hdr, f.modelCol), sports: hdrVal(row, hdr, f.sportsCol)}
		g.displayName = buildGearName(g.name, g.brand, g.model)
		gears = append(gears, g)
		imported = append(imported, database.ImportedEquipment{Source: []string{"strava:" + f.scope, g.name, g.brand, g.model},
			Name: g.displayName, Brand: g.brand, Model: g.model})
	}
	matches, err := db.MatchImportedGear(ctx, userID, "strava", f.scope, imported)
	if err != nil {
		return nil, fmt.Errorf("match %s: %w", f.file, err)
	}
	for i := range gears {
		gears[i].match = matches[i]
	}
	return gears, nil
}

// namedGear is all gear a name in the export can stand for. open means that
// a record of this name needs a decision, even if only one gear is left.
type namedGear struct {
	ids  []string
	open bool
}

// single returns the one gear a name stands for, or an empty ID.
func (n namedGear) single() string {
	if n.open || len(n.ids) != 1 {
		return ""
	}
	return n.ids[0]
}

// gearNamed looks a name up in the gear files of the export first and then in
// the account.
func gearNamed(ctx context.Context, db *database.DB, userID, scope, name string, gears []sourceGear) (namedGear, error) {
	var named namedGear
	listed := false
	for _, g := range gears {
		if name == "" || g.name != name && g.displayName != name {
			continue
		}
		listed = true
		named.open = named.open || g.match.Open()
		found := g.match.Candidates
		if g.match.ID != "" {
			found = []string{g.match.ID}
		}
		for _, id := range found {
			if !slices.Contains(named.ids, id) {
				named.ids = append(named.ids, id)
			}
		}
	}
	if listed || name == "" {
		return named, nil
	}
	var err error
	named.ids, err = db.GearIDsByName(ctx, userID, scope, name)
	return named, err
}

// stravaGearLookup returns a lookup of all gear that a gear name of an
// activity can stand for.
func stravaGearLookup(ctx context.Context, params ImportParams) (func(name string) (namedGear, error), error) {
	var gears []sourceGear
	for i, f := range gearFiles {
		rows, err := exportRows(params.Source, f.file)
		if err != nil {
			// The gear import reports the file. The names can still be
			// looked up in the account.
			slog.Warn("strava activities: cannot read gear", "module", "activities", "file_index", i+1, "reason", importutil.LogReason(err))
			continue
		}
		found, err := matchSourceGear(ctx, params.DB, params.UserID, f, rows)
		if err != nil {
			return nil, err
		}
		gears = append(gears, found...)
	}
	known := map[string]namedGear{}
	return func(name string) (namedGear, error) {
		named, ok := known[name]
		if !ok {
			var err error
			if named, err = gearNamed(ctx, params.DB, params.UserID, "", name, gears); err != nil {
				return named, err
			}
			known[name] = named
		}
		return named, nil
	}, nil
}
