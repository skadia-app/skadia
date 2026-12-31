package osm

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// regionUpdate replaces the rows of one region by those of a staging
// schema. Without one it removes them.
type regionUpdate struct {
	region, staging string
}

// updateRegion replaces one region from its staging schema in a single
// transaction on conn, together with record.
func updateRegion(ctx context.Context, conn *pgxpool.Conn, region, staging, job string, record recordImport) error {
	return importTransaction(ctx, conn, func(tx pgx.Tx) error {
		return mergeRegionRows(ctx, tx, &regionUpdate{region: region, staging: staging}, job, record)
	})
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
	if _, err := tx.Exec(ctx, `DELETE FROM osm_ways w USING osm_way_regions own
		WHERE own.region_id=$1 AND w.osm_id=own.osm_id
		  AND NOT EXISTS (SELECT FROM osm_way_regions other
			WHERE other.osm_id=own.osm_id AND other.region_id<>$1)`, u.region); err != nil {
		return fmt.Errorf("remove exclusive ways: %w", err)
	}
	for _, table := range osmtables.Names(osmtables.Junction) {
		if _, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE region_id = $1", u.region); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	for _, table := range osmtables.Names(osmtables.SourceRegion) {
		if _, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE source_region = $1", u.region); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return nil
}

func (u *regionUpdate) load(ctx context.Context, tx pgx.Tx) error {
	if err := importWays(ctx, tx, u.staging); err != nil {
		return err
	}
	for _, table := range osmtables.All() {
		var err error
		switch table.Region {
		case osmtables.SourceRegion:
			err = u.loadRows(ctx, tx, table.Name)
		case osmtables.Junction:
			_, err = tx.Exec(ctx, "INSERT INTO "+table.Name+" (osm_id, region_id) "+
				regionRows(u.staging, table.Owned)+" ON CONFLICT DO NOTHING", u.region)
		}
		if err != nil {
			return fmt.Errorf("import %s: %w", table.Name, err)
		}
	}
	return nil
}

// loadRows inserts the columns shared by file and table, and the region.
func (u *regionUpdate) loadRows(ctx context.Context, tx pgx.Tx, table string) error {
	cols, err := commonColumns(ctx, tx, u.staging, table)
	if err != nil {
		return fmt.Errorf("get columns: %w", err)
	}
	if len(cols) == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, "INSERT INTO "+table+" ("+strings.Join(cols, ", ")+", source_region) "+
		sourceRows(u.staging, table, cols, false), u.region)
	return err
}
