package offlinemap

import (
	"context"
	"log/slog"
)

// Available reports whether the offline map can be served: an overview is
// published in the manifest (read from the database, so every API instance
// reports the same state), or tilesDir holds a valid legacy archive. q may
// be nil; only the legacy archive is checked then.
func Available(ctx context.Context, q Querier, tilesDir string) bool {
	if q != nil {
		ok, err := OverviewPublished(ctx, q)
		if err != nil {
			slog.Warn("offline map: reading the published overview failed", "error", err)
		} else if ok {
			return true
		}
	}
	_, ok := LegacyArchive(ctx, tilesDir)
	return ok
}

// OverviewPublished reports whether the manifest has a published overview
// (the router's managed mode).
func OverviewPublished(ctx context.Context, q Querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM geo_offline_cells
			 WHERE cell = 'overview' AND key IS NOT NULL)`).Scan(&ok)
	return ok, err
}
