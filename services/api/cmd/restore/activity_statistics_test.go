package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

type restoreRefreshTrace struct{ calls int }

func (r *restoreRefreshTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (r *restoreRefreshTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	if q.CommandTag.String() == "ANALYZE" && q.Err == nil {
		r.calls++
	}
}

func TestRestoreStatisticsAtClose(t *testing.T) {
	ctx, base, user := restoreEnv(t)
	// Use enough points for the restore's GPS identity check.
	var track strings.Builder
	track.WriteString(`<gpx version="1.1"><trk><type>cycling</type><trkseg>`)
	for i := range 12 {
		fmt.Fprintf(&track, `<trkpt lat="-40.1%02d" lon="-149.5"><time>2033-04-04T08:%02d:00Z</time></trkpt>`, i, i)
	}
	track.WriteString("</trkseg></trk></gpx>")
	ride := track.String()
	path := filepath.Join(t.TempDir(), "ride.gpx")
	if err := os.WriteFile(path, []byte(ride), 0600); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(ride)))
	var firstID string
	run := func(strategy importer.ConflictStrategy, want int) {
		t.Helper()
		trace := &restoreRefreshTrace{}
		cfg := base.Pool.Config()
		cfg.ConnConfig.Tracer = trace
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		db := &database.DB{Pool: pool}
		status, id, err := restoreOne(ctx, db, user, sidecar.MetaFile{}, path, user+"/ride.gpx", int64(len(ride)), hash, "application/gpx+xml", strategy, nil)
		if err != nil || strings.HasPrefix(status, "SKIP") != (want == 0) {
			t.Fatalf("restore: %q, %v", status, err)
		}
		if id == "" || firstID != "" && firstID != id {
			t.Fatal("restore did not match the same recording")
		}
		firstID = id
		if trace.calls != 0 {
			t.Fatal("refresh ran before shutdown")
		}
		db.Close()
		if trace.calls != want {
			t.Fatalf("restore %s: got %d refreshes, want %d", status, trace.calls, want)
		}
	}
	run(importer.StrategyReplaceAll, 1)
	run(importer.StrategySkip, 0)
	run(importer.StrategyReplaceAll, 1)
}
