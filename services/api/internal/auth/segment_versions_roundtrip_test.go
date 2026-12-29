package auth

import (
	"archive/zip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSegmentVersionsExportImportRoundTrip_DB(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	source, target, legacyTarget := createUserForGearTest(t, pool), createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM segments WHERE created_by = ANY($1::uuid[])`, []string{source, target, legacyTarget})
	})

	line := `{"type":"LineString","coordinates":[[8.1,49.1],[8.11,49.11]]}`
	makeSegment := func(name string, climb, terrain string) *model.Segment {
		t.Helper()
		seg, err := db.CreateSegment(ctx, source, &model.SegmentCreate{
			Name:         name,
			SportGroup:   "generic",
			SegmentType:  "standard",
			GeoJSONTrack: line,
			ClimbType:    climb,
			TerrainType:  terrain,
			Visibility:   "private",
		})
		if err != nil {
			t.Fatalf("CreateSegment %s: %v", name, err)
		}
		return seg
	}
	updateSegment := func(segID string, upd model.SegmentUpdate) {
		t.Helper()
		cur, err := db.GetSegmentWithOptions(ctx, segID, source, false, database.GetSegmentOptions{IncludeState: true})
		if err != nil || cur == nil {
			t.Fatalf("GetSegment %s: %v", segID, err)
		}
		upd.State = cur.State
		if _, err := db.UpdateSegment(ctx, segID, source, false, &upd); err != nil {
			t.Fatalf("UpdateSegment %s: %v", segID, err)
		}
	}
	dayAgo := func(days int) *model.SegmentVersionChange {
		day := time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
		return &model.SegmentVersionChange{
			Kind:         model.SegmentVersionChangeChangedSince,
			ValidFromDay: day,
			TimeZone:     "UTC",
			Comparable:   new(false),
		}
	}

	// Segment 1: v1 unrestricted, v2 cycling-only (retired), v3 running-only (valid after retired v2).
	segWithNewer := makeSegment("roundtrip-newer", "bergauf", "standard")
	updateSegment(segWithNewer.ID, model.SegmentUpdate{
		SegmentType:       new("trail"),
		AllowedPredicates: json.RawMessage(`[{"sport":"cycling"}]`),
		ClimbType:         new("bergab"),
		TerrainType:       new("trail"),
		VersionChange:     dayAgo(10),
	})
	// Retire v2 and re-open v1 as removal does, then add v3 after it.
	if _, err := pool.Exec(ctx, `
		UPDATE segment_versions SET validity_basis = 'rollback_retired', change_note = NULL
		WHERE segment_id = $1 AND version_number = 2
	`, segWithNewer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE segment_versions SET valid_until_at = NULL
		WHERE segment_id = $1 AND version_number = 1
	`, segWithNewer.ID); err != nil {
		t.Fatal(err)
	}
	updateSegment(segWithNewer.ID, model.SegmentUpdate{
		SegmentType:       new("standard"),
		AllowedPredicates: json.RawMessage(`[{"sport":"running"}]`),
		ClimbType:         new("standard"),
		TerrainType:       new("standard"),
		VersionChange:     dayAgo(5),
	})

	// Segment 2: v1 unrestricted (valid until NULL), v2 cycling-only (retired, no version after it).
	segRetiredLast := makeSegment("roundtrip-retired-last", "bergauf", "standard")
	updateSegment(segRetiredLast.ID, model.SegmentUpdate{
		AllowedPredicates: json.RawMessage(`[{"sport":"cycling"}]`),
		VersionChange:     dayAgo(8),
	})
	if _, err := pool.Exec(ctx, `
		UPDATE segment_versions SET validity_basis = 'rollback_retired', change_note = NULL
		WHERE segment_id = $1 AND version_number = 2
	`, segRetiredLast.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE segment_versions SET valid_until_at = NULL
		WHERE segment_id = $1 AND version_number = 1
	`, segRetiredLast.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE segments SET allowed_predicates = NULL, sport_group = 'generic'
		WHERE id = $1
	`, segRetiredLast.ID); err != nil {
		t.Fatal(err)
	}

	// Segment 3: v1 unrestricted, v2 cycling-only (both active in timeline).
	segTwoActive := makeSegment("roundtrip-two-active", "bergauf", "standard")
	updateSegment(segTwoActive.ID, model.SegmentUpdate{
		AllowedPredicates: json.RawMessage(`[{"sport":"cycling"}]`),
		ClimbType:         new("bergab"),
		TerrainType:       new("trail"),
		VersionChange:     dayAgo(4),
	})

	changeCourse := func(id, track string, change *model.SegmentVersionChange) *model.UpdatedSegment {
		t.Helper()
		seg, err := db.GetSegmentWithOptions(ctx, id, source, false, database.GetSegmentOptions{IncludeState: true})
		if err != nil {
			t.Fatal(err)
		}
		result, err := db.ChangeSegmentCourse(ctx, id, source, model.SegmentCourseUpdate{
			State: seg.State, GeoJSONTrack: track, VersionChange: change,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	const corrected = `{"type":"LineString","coordinates":[[8.1,49.1],[8.12,49.12]]}`
	for _, name := range []string{"roundtrip-corrected", "roundtrip-followup"} {
		seg := makeSegment(name, "bergauf", "trail")
		changeCourse(seg.ID, corrected, &model.SegmentVersionChange{Kind: model.SegmentVersionChangeCorrection})
		if name == "roundtrip-followup" {
			changeCourse(seg.ID, line, dayAgo(3))
		}
	}

	restored := makeSegment("roundtrip-restored", "bergab", "trail")
	newer := changeCourse(restored.ID, corrected, dayAgo(3))
	var newest string
	if err := pool.QueryRow(ctx, `SELECT id FROM segment_versions WHERE segment_id=$1 AND version_number=2`, restored.ID).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RemoveSegmentVersion(ctx, restored.ID, newest, source, model.SegmentVersionRemovalRequest{State: newer.State}); err != nil {
		t.Fatal(err)
	}

	type versionSnapshot struct {
		track       string
		reversed    bool
		meta, note  *string
		from        *time.Time
		num         int
		basis       string
		fromAt      *time.Time
		untilAt     *time.Time
		segType     string
		predSet     bool
		preds       *string
		bidir       bool
		elevKind    string
		climbType   string
		terrainType string
	}
	loadVersions := func(ownerID, segName string) []versionSnapshot {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT sv.version_number, sv.validity_basis, sv.valid_from_at, sv.valid_until_at,
			       sv.eligibility_segment_type, sv.eligibility_allowed_predicates_set,
			       sv.eligibility_allowed_predicates::text, sv.eligibility_bidirectional,
			       sv.eligibility_elevation_kind, sv.climb_type, sv.terrain_type,
                   ST_AsGeoJSON(sv.track), sv.reversed, sv.segment_type_meta::text, sv.change_note, sv.valid_from
			FROM segment_versions sv
			JOIN segments s ON s.id = sv.segment_id
			WHERE s.created_by = $1 AND s.name = $2
			ORDER BY sv.version_number
		`, ownerID, segName)
		if err != nil {
			t.Fatalf("loadVersions %s: %v", segName, err)
		}
		defer rows.Close()
		var out []versionSnapshot
		for rows.Next() {
			var v versionSnapshot
			if err := rows.Scan(
				&v.num, &v.basis, &v.fromAt, &v.untilAt,
				&v.segType, &v.predSet, &v.preds, &v.bidir,
				&v.elevKind, &v.climbType, &v.terrainType, &v.track, &v.reversed, &v.meta, &v.note, &v.from,
			); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}

	exportZip := runExportForUser(t, pool, source)
	src, err := dataimport.NewZipSource(exportZip)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}
	res, err := engine.RunImport(ctx, dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("RunImport errors: %+v", res.Errors)
	}

	for _, name := range []string{"roundtrip-newer", "roundtrip-retired-last", "roundtrip-two-active", "roundtrip-restored", "roundtrip-corrected", "roundtrip-followup"} {
		want := loadVersions(source, name)
		got := loadVersions(target, name)
		if len(got) != len(want) {
			t.Fatalf("%s: imported %d versions, want %d", name, len(got), len(want))
		}
		for i := range want {
			w, g := want[i], got[i]
			if g.track != w.track || g.reversed != w.reversed || !sameOptString(g.meta, w.meta) ||
				!sameOptString(g.note, w.note) || !sameOptTime(g.from, w.from) || g.num != w.num || g.basis != w.basis ||
				!sameOptTime(g.fromAt, w.fromAt) || !sameOptTime(g.untilAt, w.untilAt) ||
				g.segType != w.segType || g.predSet != w.predSet ||
				!sameOptString(g.preds, w.preds) || g.bidir != w.bidir ||
				g.elevKind != w.elevKind || g.climbType != w.climbType || g.terrainType != w.terrainType {
				t.Errorf("%s v%d mismatch:\n got  %+v\n want %+v", name, w.num, g, w)
			}
		}
	}

	// Verify v1 of roundtrip-two-active stayed unrestricted despite v2 being cycling-only.
	twoActive := loadVersions(target, "roundtrip-two-active")
	if twoActive[0].predSet || twoActive[0].preds != nil {
		t.Fatalf("roundtrip-two-active v1 predicates = (set=%v, preds=%v), want unrestricted", twoActive[0].predSet, twoActive[0].preds)
	}
	// Specifically assert retired-last: v1 stayed open-ended (valid_until_at == nil).
	retiredLast := loadVersions(target, "roundtrip-retired-last")
	if retiredLast[0].untilAt != nil {
		t.Fatalf("roundtrip-retired-last v1 valid_until_at = %v, want nil", retiredLast[0].untilAt)
	}

	// Legacy export without climb_type and terrain_type columns fills from segment.
	legacyZip := stripSegmentVersionColumns(t, exportZip, "climb_type", "terrain_type")
	legacySrc, err := dataimport.NewZipSource(legacyZip)
	if err != nil {
		t.Fatal(err)
	}
	defer legacySrc.Close()
	legacyRes, err := engine.RunImport(ctx, dataimport.ImportInput{Source: legacySrc, TargetUserID: legacyTarget})
	if err != nil {
		t.Fatalf("legacy RunImport: %v", err)
	}
	if len(legacyRes.Errors) != 0 {
		t.Fatalf("legacy RunImport errors: %+v", legacyRes.Errors)
	}
	legacyTwo := loadVersions(legacyTarget, "roundtrip-two-active")
	if len(legacyTwo) != 2 {
		t.Fatalf("legacy roundtrip-two-active versions = %d, want 2", len(legacyTwo))
	}
	for _, v := range legacyTwo {
		if v.climbType != "bergab" || v.terrainType != "trail" {
			t.Errorf("legacy v%d profile = (%q, %q), want segment values (bergab, trail)", v.num, v.climbType, v.terrainType)
		}
	}
}

func sameOptTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameOptString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func stripSegmentVersionColumns(t *testing.T, srcZip string, drop ...string) string {
	t.Helper()
	r, err := zip.OpenReader(srcZip)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	dstPath := filepath.Join(t.TempDir(), "legacy-export.zip")
	f, err := os.Create(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, file := range r.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		switch file.Name {
		case "manifest.json":
			var manifest map[string]any
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			if cols, ok := manifest["columns"].(map[string]any); ok {
				if svCols, ok := cols["segment_versions"].([]any); ok {
					filtered := make([]any, 0, len(svCols))
					for _, c := range svCols {
						if s, ok := c.(string); ok && slices.Contains(drop, s) {
							continue
						}
						filtered = append(filtered, c)
					}
					cols["segment_versions"] = filtered
				}
			}
			raw, err = json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
		case "data/segment_versions.json":
			var rows []map[string]any
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				for _, col := range drop {
					delete(row, col)
				}
			}
			raw, err = json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
		}
		w, err := zw.Create(file.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return dstPath
}
