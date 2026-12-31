package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// regionUpdate replaces the rows of one region by those of a staging
// schema. Without one it removes them.
type regionUpdate struct {
	region, staging string
	// compare leaves rows alone that equal the file. Otherwise every row
	// counts as changed. Ways and their links are always rewritten.
	compare bool
	// compared holds the tables with rows to keep.
	compared map[string]comparison
	changes  map[string]*rowChanges
}

// rowChanges counts the rows of the region in one table.
type rowChanges struct{ unchanged, deleted, inserted, overwritten int64 }

func (u *regionUpdate) count(table string) *rowChanges {
	if u.changes == nil {
		u.changes = make(map[string]*rowChanges)
	}
	if u.changes[table] == nil {
		u.changes[table] = new(rowChanges)
	}
	return u.changes[table]
}

// updateRegion replaces one region from its staging schema in a single
// transaction on conn, together with record. If the comparison cannot be
// used, it rolls back and replaces every row once. The returned update tells
// by its compare field which of the two was committed.
func updateRegion(ctx context.Context, conn *pgxpool.Conn, region, staging, job string, record recordImport) (*regionUpdate, error) {
	attempt := func(compare bool) (*regionUpdate, error) {
		u := &regionUpdate{region: region, staging: staging, compare: compare}
		return u, importTransaction(ctx, conn, func(tx pgx.Tx) error {
			return mergeRegionRows(ctx, tx, u, job, record)
		})
	}
	u, err := attempt(true)
	if errors.Is(err, errNotCompared) && !errors.Is(err, errUncertain) {
		slog.Warn("osm import: replacing the region without a comparison", "region", region, "reason", err)
		u, err = attempt(false)
	}
	if err == nil {
		u.log()
	}
	return u, err
}

// log reports what a committed update wrote. Rows removed and flags changed
// by the clean-up of routes are not counted.
func (u *regionUpdate) log() {
	for _, table := range osmtables.All() {
		c := u.count(table.Name)
		slog.Info("osm import: table updated", "region", u.region, "table", table.Name,
			"unchanged", c.unchanged, "deleted", c.deleted, "inserted", c.inserted, "overwritten", c.overwritten,
			"repeated_without_comparison", !u.compare)
	}
}

func mergeRegionRows(ctx context.Context, tx pgx.Tx, u *regionUpdate, job string, record recordImport) error {
	if err := lockStaging(ctx, tx, u.staging); err != nil {
		return err
	}
	return withStagingInput(ctx, tx, u.staging, func(ctx context.Context) error {
		if err := writeForJob(ctx, tx, job, u.region, func() error {
			return replaceRegion(ctx, tx, u)
		}); err != nil {
			return err
		}
		if record == nil {
			return nil
		}
		return record(ctx, tx)
	})
}

func (u *regionUpdate) write(ctx context.Context, tx pgx.Tx) error {
	slog.Info("osm import: replacing region data", "region", u.region, "schema", u.staging)
	// Compare every table before the first write. A comparison that fails
	// then leaves no dead rows behind.
	if u.compare {
		// Ways are written first. Lock them before the comparison reads other
		// tables, or a migration that locks ways first would deadlock.
		if _, err := tx.Exec(ctx, "LOCK TABLE osm_ways IN ROW EXCLUSIVE MODE"); err != nil {
			return fmt.Errorf("lock ways: %w", err)
		}
		if err := u.compareTables(ctx, tx); err != nil {
			return err
		}
	}
	if err := u.clear(ctx, tx); err != nil {
		return err
	}
	if u.staging != "" {
		if err := u.load(ctx, tx); err != nil {
			return err
		}
	}
	slog.Info("osm import: region data replaced", "region", u.region)
	return nil
}

func (u *regionUpdate) clear(ctx context.Context, tx pgx.Tx) error {
	// Check ownership before removing the links. No later step needs a
	// temporary copy of every exclusive way in a large region.
	tag, err := tx.Exec(ctx, `DELETE FROM osm_ways w USING osm_way_regions own
		WHERE own.region_id=$1 AND w.osm_id=own.osm_id
		  AND NOT EXISTS (SELECT FROM osm_way_regions other
			WHERE other.osm_id=own.osm_id AND other.region_id<>$1)`, u.region)
	if err != nil {
		return fmt.Errorf("remove exclusive ways: %w", err)
	}
	u.count("osm_ways").deleted = tag.RowsAffected()
	for _, kind := range []osmtables.Region{osmtables.Junction, osmtables.SourceRegion} {
		for _, table := range osmtables.All() {
			if table.Region != kind {
				continue
			}
			remove := u.clearRows
			if kind == osmtables.Junction {
				remove = u.clearLinks
			}
			if err := remove(ctx, tx, table); err != nil {
				return fmt.Errorf("clear %s: %w", table.Name, err)
			}
		}
	}
	return nil
}

func (u *regionUpdate) clearLinks(ctx context.Context, tx pgx.Tx, table osmtables.Table) error {
	remove := "DELETE FROM " + table.Name + " l WHERE region_id = $1"
	keep := u.compare && table.Owned != "osm_ways"
	if keep {
		remove += " AND NOT EXISTS (SELECT FROM " + u.staging + "." + table.Owned + " s WHERE s.osm_id = l.osm_id)"
	}
	tag, err := tx.Exec(ctx, remove, u.region)
	if err != nil {
		return err
	}
	changes := u.count(table.Name)
	changes.deleted = tag.RowsAffected()
	if !keep {
		return nil
	}
	return tx.QueryRow(ctx, "SELECT count(*) FROM "+table.Name+" WHERE region_id = $1", u.region).Scan(&changes.unchanged)
}

func (u *regionUpdate) clearRows(ctx context.Context, tx pgx.Tx, table osmtables.Table) error {
	remove, args := "DELETE FROM "+table.Name+" WHERE source_region = $1", []any{u.region}
	c, compared := u.compared[table.Name]
	if compared {
		// A place can be reused after its row is gone, so the row must
		// also come from the same transaction as in the comparison. Rows
		// inserted since then are not noticed.
		remove, args = `DELETE FROM `+table.Name+` t USING `+c.stock+` s
			WHERE t.ctid = s.place AND t.xmin = s.writer
			  AND NOT EXISTS (SELECT FROM `+c.same+` k WHERE k.image = s.image)`, nil
	}
	tag, err := tx.Exec(ctx, remove, args...)
	if err != nil {
		return err
	}
	if compared && tag.RowsAffected() != c.changed {
		return fmt.Errorf("%w: found %d of %d changed rows, others were written meanwhile",
			errNotCompared, tag.RowsAffected(), c.changed)
	}
	changes := u.count(table.Name)
	changes.deleted, changes.unchanged = tag.RowsAffected(), c.unchanged
	return nil
}

func (u *regionUpdate) load(ctx context.Context, tx pgx.Tx) error {
	ways := u.count("osm_ways")
	var err error
	if ways.inserted, ways.overwritten, err = importWays(ctx, tx, u.staging); err != nil {
		return err
	}
	for _, table := range osmtables.All() {
		var tag pgconn.CommandTag
		switch table.Region {
		case osmtables.SourceRegion:
			tag, err = u.loadRows(ctx, tx, table.Name)
		case osmtables.Junction:
			tag, err = tx.Exec(ctx, "INSERT INTO "+table.Name+" (osm_id, region_id) "+
				regionRows(u.staging, table.Owned)+" ON CONFLICT DO NOTHING", u.region)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("import %s: %w", table.Name, err)
		}
		u.count(table.Name).inserted = tag.RowsAffected()
	}
	return nil
}

// loadRows inserts the columns shared by file and table, and the region. It
// runs even if no row is left to insert: a column that cannot take the type
// of the file fails every update.
func (u *regionUpdate) loadRows(ctx context.Context, tx pgx.Tx, table string) (tag pgconn.CommandTag, err error) {
	cols, err := commonColumns(ctx, tx, u.staging, table)
	if err != nil {
		return tag, fmt.Errorf("get columns: %w", err)
	}
	if len(cols) == 0 {
		return tag, nil
	}
	rows := sourceRows(u.staging, table, cols, false)
	if c, ok := u.compared[table]; ok {
		rows = "SELECT f.* FROM (" + rows + ") f WHERE NOT EXISTS (SELECT FROM " + c.same +
			" k WHERE k.image = " + rowImage("f", cols) + ")"
	}
	return tx.Exec(ctx, "INSERT INTO "+table+" ("+strings.Join(cols, ", ")+", source_region) "+rows, u.region)
}
