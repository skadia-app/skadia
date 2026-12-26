package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestRestoreOneReplacement(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	id, _ := newWalk(t, ctx, db, user)
	const gpx = `<gpx version="1.1"><trk><type>hiking</type><trkseg>
		<trkpt lat="-51.7" lon="-141.3"><time>2033-03-04T08:00:00Z</time></trkpt>
		<trkpt lat="-51.66" lon="-141.3"><time>2033-03-04T09:00:00Z</time></trkpt>
	</trkseg></trk></gpx>`
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(gpx)))
	path := filepath.Join(t.TempDir(), "walk.gpx")
	if err := os.WriteFile(path, []byte(gpx), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := func() (string, string, error) {
		return restoreOne(ctx, db, user, sidecar.MetaFile{}, path, user+"/walk.gpx",
			int64(len(gpx)), hash, "application/gpx+xml", importer.StrategyReplaceAll, nil)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET file_hash=$2, import_pending_hash=$2 WHERE id=$1`, id, hash); err != nil {
		t.Fatal(err)
	}
	// Even the same file may belong to a pending regular import.
	if status, got, err := restore(); err != nil || got != id || !strings.HasPrefix(status, "SKIP") {
		t.Fatalf("restore during import = %q, %q, %v", status, got, err)
	}
	if err := db.CompleteActivityImport(ctx, user, id, hash); err != nil {
		t.Fatalf("restore consumed another import: %v", err)
	}

	// An older restore could leave these markers without a pending hash.
	// Their owner cannot be identified, so a retry must not consume them.
	for _, markers := range [][]string{{"processing"}, {"totals"}, {"processing", "totals"}} {
		if err := db.SetRuleSourcesUnavailable(ctx, user, id, true, markers...); err != nil {
			t.Fatal(err)
		}
		if status, got, err := restore(); err != nil || got != id || !strings.HasPrefix(status, "SKIP") {
			t.Errorf("restore with %v = %q, %q, %v", markers, status, got, err)
		}
		var preserved bool
		if err := db.Pool.QueryRow(ctx, `SELECT rule_unavailable_sources @> $2::text[]
			FROM activities WHERE id=$1`, id, markers).Scan(&preserved); err != nil || !preserved {
			t.Fatalf("restore consumed %v: %v", markers, err)
		}
		if err := db.SetRuleSourcesUnavailable(ctx, user, id, false, markers...); err != nil {
			t.Fatal(err)
		}
	}

	// Fail the totals write after the replacement has written the file identity.
	before, _, _ := distanceOf(t, ctx, db, id)
	constraint := "reject_restore_distance_" + strings.ReplaceAll(id, "-", "")
	if _, err := db.Pool.Exec(ctx, fmt.Sprintf(`ALTER TABLE activities ADD CONSTRAINT %s
		CHECK (id <> '%s' OR distance_m < 3000) NOT VALID`, constraint, id)); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if _, err := db.Pool.Exec(ctx, "ALTER TABLE activities DROP CONSTRAINT "+constraint); err != nil {
				t.Fatal(err)
			}
		}()
		if _, _, err := restore(); err == nil || !strings.Contains(err.Error(), constraint) {
			t.Fatalf("expected totals write failure, got %v", err)
		}
	}()
	if d, _, _ := distanceOf(t, ctx, db, id); d != before {
		t.Fatalf("failed restore changed distance from %v to %v", before, d)
	}
	checkReady := func(format string) {
		t.Helper()
		info, err := db.GetActivityReprocessInfo(ctx, id)
		if err != nil || info == nil || info.ImportPending || info.TotalsUnavailable || info.FileFormat != format || info.FileHash != hash {
			t.Errorf("want available %s recording with the original hash, got %+v, %v", format, info, err)
		}
		var processing bool
		if err := db.Pool.QueryRow(ctx, `SELECT 'processing'=ANY(rule_unavailable_sources)
			OR cardinality(rule_pending_gear_ids)>0 OR rule_gear_handoff_until IS NOT NULL
			FROM activities WHERE id=$1`, id).Scan(&processing); err != nil || processing {
			t.Errorf("gear processing still open = %t, %v", processing, err)
		}
	}
	checkReady("fit")
	if status, got, err := restore(); err != nil || got != id || status != "OK" {
		t.Fatalf("retry replacement = %q, %q, %v", status, got, err)
	}
	checkReady("gpx")
	if d, _, _ := distanceOf(t, ctx, db, id); d < 4000 {
		t.Fatalf("replacement distance = %v, want the new file value", d)
	}
	// The same file changes only the timer on this retry. The totals alone
	// would not request a refresh of derived results.
	if _, err := db.Pool.Exec(ctx, "UPDATE activities SET timer_time_s=123 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, "DELETE FROM activity_derived_recompute_queue WHERE activity_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if status, _, err := restore(); err != nil || status != "OK" {
		t.Fatalf("timer replacement = %q, %v", status, err)
	}
	var queued bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue
		WHERE activity_id=$1 AND recompute_derived)`, id).Scan(&queued); err != nil || !queued {
		t.Errorf("timer change queued = %v, %v", queued, err)
	}
	start := time.Date(2033, 3, 4, 8, 5, 0, 0, time.UTC)
	if err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		changed, _, err := activityedit.RecordTrimTx(ctx, db, tx, activityedit.Trim{
			UserID: user, ActivityID: id, Start: &start, Mode: activityedit.TrimNarrow,
		})
		if err == nil && !changed {
			t.Error("trim after restore made no change")
		}
		return err
	}); err != nil {
		t.Fatalf("trim after restore: %v", err)
	}
}
