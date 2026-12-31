package osm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// errNotCompared rolls back an update whose comparison cannot be used. The
// region is then replaced without one.
var errNotCompared = errors.New("region comparison unusable")

// comparison names the temporary tables of one compared table: the stored
// rows of the region with their images, and the images of unchanged rows.
// Ways have no stock, and their unchanged rows are known by osm_id.
type comparison struct {
	stock, same        string
	unchanged, changed int64
}

// rowImage identifies the types and values of the columns in the lossless
// binary form of the database. Rows that differ in a type, a digit, the
// order of points, or NULL against an empty text have different images.
func rowImage(alias string, cols []string) string {
	return "sha256(record_send(ROW(" + alias + "." + strings.Join(cols, ","+alias+".") + ")))"
}

// compareTables finds the unchanged ways and, in every table with a region
// on the row, the unchanged rows. Links need no comparison. It compares only
// what the file supplies and predicts no later step, so a repaired area
// counts as changed. It reads every stored value, unlike a plain
// replacement: a damaged one must not stop the update.
func (u *regionUpdate) compareTables(ctx context.Context, tx pgx.Tx) error {
	u.compared = make(map[string]comparison)
	for _, table := range osmtables.All() {
		compare := u.compareRows
		switch table.Region {
		case osmtables.Junction:
			continue
		case osmtables.ViaJunction:
			compare = u.compareWays
		}
		c, err := compare(ctx, tx, table.Name)
		if isCorruptionError(err) {
			return fmt.Errorf("%w: compare %s: %w", errNotCompared, table.Name, err)
		}
		if err != nil {
			return fmt.Errorf("compare %s: %w", table.Name, err)
		}
		// With nothing to keep, the plain statements do the same work.
		if c.unchanged > 0 {
			u.compared[table.Name] = c
		}
	}
	return nil
}

// compareWays finds the ways of the file whose stored row has the same
// values, whatever regions own it. A way without a length counts as changed,
// so writing it adds the length.
func (u *regionUpdate) compareWays(ctx context.Context, tx pgx.Tx, table string) (comparison, error) {
	c := comparison{same: "_same_" + table}
	cols, err := commonColumns(ctx, tx, u.staging, table)
	if err != nil || len(cols) == 0 {
		return c, err
	}
	// Without MATERIALIZED, every parallel worker can read and sort the whole
	// file.
	tag, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s ON COMMIT DROP AS
		WITH f AS MATERIALIZED (%s)
		SELECT w.osm_id FROM f JOIN %s w ON w.osm_id = f.osm_id
		WHERE w.length_m IS NOT NULL AND %s = f.image`,
		c.same, chosenWays(u.staging, "s.osm_id, "+rowImage("s", cols)+" AS image", ""), table, rowImage("w", cols)))
	if err != nil {
		return c, err
	}
	c.unchanged = tag.RowsAffected()
	_, err = tx.Exec(ctx, "ANALYZE "+c.same)
	return c, err
}

// compareRows matches the stored rows with those the import would insert.
// Equal rows are unchanged only if both sides have the same number of them.
// No row needs a key.
func (u *regionUpdate) compareRows(ctx context.Context, tx pgx.Tx, table string) (comparison, error) {
	c := comparison{stock: "_stock_" + table, same: "_same_" + table}
	cols, err := commonColumns(ctx, tx, u.staging, table)
	if err != nil || len(cols) == 0 {
		return c, err
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s ON COMMIT DROP AS
		SELECT t.ctid AS place, t.xmin AS writer, %s AS image FROM %s t WHERE source_region = $1`,
		c.stock, rowImage("t", cols), table), u.region)
	if err != nil || tag.RowsAffected() == 0 {
		return c, err
	}
	total := tag.RowsAffected()
	if _, err := tx.Exec(ctx, "ANALYZE "+c.stock); err != nil {
		return c, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s ON COMMIT DROP AS
		SELECT image, copies FROM
			(SELECT image, count(*) AS copies FROM (SELECT %s AS image FROM (%s) f) i GROUP BY image) file
			JOIN (SELECT image, count(*) AS copies FROM %s GROUP BY image) stock USING (image, copies)`,
		c.same, rowImage("f", cols), sourceRows(u.staging, table, cols, false), c.stock), u.region); err != nil {
		return c, err
	}
	if _, err := tx.Exec(ctx, "ANALYZE "+c.same); err != nil {
		return c, err
	}
	if err := tx.QueryRow(ctx, "SELECT COALESCE(sum(copies), 0)::bigint FROM "+c.same).Scan(&c.unchanged); err != nil {
		return c, err
	}
	c.changed = total - c.unchanged
	return c, nil
}
