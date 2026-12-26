package dataimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// This is personal export/import, not a database backup or an API restart test.
// For unsplit activities RunImport queues enrichment without replaying the original.
// The two stages below deliberately distinguish that gap from an explicit,
// supported importer rebuild using each restored account's remapped file.
func TestPersonalRestoreActivityReadsAfterExplicitOriginalRebuild(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	readConfig := pool.Config()
	readConfig.MaxConns = 1
	role := dbrole.ForDatabase(dbrole.Readonly, readConfig.ConnConfig.Database)
	readConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	readPool, err := pgxpool.NewWithConfig(ctx, readConfig)
	mustRestoreNoError(t, err)
	t.Cleanup(readPool.Close)
	h := &handler.Handler{DB: &database.DB{Pool: readPool}, Settings: settings.NewStoreForTest(map[string]string{})}
	router := chi.NewRouter()
	router.Get("/activities/{id}/dive", h.GetActivityDiveInfo)
	router.Get("/activities/{id}/zone-distribution", h.GetZoneDistribution)
	router.Get("/activities/{id}/best-efforts", h.GetActivityBestEfforts)
	router.Get("/best-effort-exclusions", h.GetBestEffortExclusions)

	for _, mode := range []struct {
		name      string
		threshold int64
		format    gdprartifacts.ArtifactFormat
		legacy    bool
	}{
		{"single_zip", 1 << 30, gdprartifacts.ArtifactFormatSingleZIP, false},
		{"multipart", 1, gdprartifacts.ArtifactFormatMultipart, false},
		{"legacy_single_zip", 1 << 30, gdprartifacts.ArtifactFormatSingleZIP, true},
		{"legacy_multipart", 1, gdprartifacts.ArtifactFormatMultipart, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			sourceID := createTagRestoreTestUser(t, pool)
			targetID := createTagRestoreTestUser(t, pool)
			mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, sourceID))
			mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, targetID))
			_, err := pool.Exec(ctx, `UPDATE users SET birth_date='1986-04-12',max_hr_bpm=180,max_hr_detected_bpm=193 WHERE id=$1`, sourceID)
			mustRestoreNoError(t, err)
			_, err = pool.Exec(ctx, `UPDATE users SET password_hash='synthetic-target-credential',is_admin=true WHERE id=$1`, targetID)
			mustRestoreNoError(t, err)
			identity := func() string {
				var result string
				mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT jsonb_build_array(id,email,username,password_hash,is_admin)::text FROM users WHERE id=$1`, targetID).Scan(&result))
				return result
			}
			beforeIdentity := identity()
			dir := t.TempDir()
			fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
			service := &importer.Service{DB: db, ShadowFS: fs}
			bestService := &bestefforts.Service{Store: db}
			diveName, runName := "recording.fit", "recording.fit"
			if mode.legacy {
				// The old name-only layout can represent only unambiguous names.
				diveName, runName = "dive.fit", "run.fit"
			}
			sourceDive, diveHash := importRestoreRecording(t, ctx, service, fs, sourceID, true, diveName)
			sourceRun, runHash := importRestoreRecording(t, ctx, service, fs, sourceID, false, runName)
			mustRestoreNoError(t, bestService.RecalcAll(ctx, sourceID, nil))
			mustRestoreNoError(t, db.UpsertBestEffortExclusion(ctx, sourceID, sourceRun, "dist_1km"))

			var sourceDiveInfo handler.DiveInfo
			readRestoreResponse(t, router, sourceID, "/activities/"+sourceDive+"/dive", http.StatusOK, &sourceDiveInfo)
			if sourceDiveInfo.Settings == nil {
				t.Fatal("sourceDiveInfo.Settings is missing")
			}
			if sourceDiveInfo.Settings.GfLow != 30 {
				t.Fatal("sourceDiveInfo.Settings.GfLow differs from 30")
			}
			if sourceDiveInfo.Settings.GfHigh != 85 {
				t.Fatal("sourceDiveInfo.Settings.GfHigh differs from 85")
			}
			if len(sourceDiveInfo.Gases) != 1 {
				t.Fatalf("sourceDiveInfo.Gases length = %d, want 1", len(sourceDiveInfo.Gases))
			}
			if sourceDiveInfo.Gases[0].OxygenPct != 21 {
				t.Fatal("sourceDiveInfo.Gases[0].OxygenPct differs from 21")
			}
			if sourceDiveInfo.Po2Stats == nil {
				t.Fatal("sourceDiveInfo.Po2Stats is missing")
			}
			if !(math.Abs(sourceDiveInfo.Po2Stats.MinPo2-.2) <= .00001) {
				t.Fatalf("sourceDiveInfo.Po2Stats.MinPo2 = %v, want .2 within .00001", sourceDiveInfo.Po2Stats.MinPo2)
			}
			if !(math.Abs(sourceDiveInfo.Po2Stats.MaxPo2-1.3) <= .00001) {
				t.Fatalf("sourceDiveInfo.Po2Stats.MaxPo2 = %v, want 1.3 within .00001", sourceDiveInfo.Po2Stats.MaxPo2)
			}
			if sourceDiveInfo.Po2Stats.MaxPo2Depth == nil {
				t.Fatal("sourceDiveInfo.Po2Stats.MaxPo2Depth is missing")
			}
			if !(math.Abs(*sourceDiveInfo.Po2Stats.MaxPo2Depth-20) <= .00001) {
				t.Fatalf("*sourceDiveInfo.Po2Stats.MaxPo2Depth = %v, want 20 within .00001", *sourceDiveInfo.Po2Stats.MaxPo2Depth)
			}
			var sourceZones model.ZoneDistributionResponse
			readRestoreResponse(t, router, sourceID, "/activities/"+sourceRun+"/zone-distribution", http.StatusOK, &sourceZones)
			if sourceZones.HasFitZones {
				t.Fatal("sourceZones.HasFitZones must be false")
			}
			if len(sourceZones.HRZones) == 0 {
				t.Fatal("sourceZones.HRZones is empty")
			}
			foundPopulatedZone := false
			for _, zone := range sourceZones.HRZones {
				if zone.Seconds > 0 {
					if zone.ZoneHigh == nil {
						t.Fatal("zone.ZoneHigh is missing")
					}
					if !(math.Abs(*zone.ZoneHigh-126) <= .00001) {
						t.Fatalf("*zone.ZoneHigh = %v, want 126 within .00001", *zone.ZoneHigh)
					}
					foundPopulatedZone = true
				}
			}
			if !foundPopulatedZone {
				t.Fatal("foundPopulatedZone must be true")
			}
			var sourceEfforts restoreEffortResponse
			readRestoreResponse(t, router, sourceID, "/activities/"+sourceRun+"/best-efforts", http.StatusOK, &sourceEfforts)
			if len(sourceEfforts.BestEfforts) == 0 {
				t.Fatal("sourceEfforts.BestEfforts is empty")
			}
			var sourceExclusions []database.BestEffortExclusion
			readRestoreResponse(t, router, sourceID, "/best-effort-exclusions", http.StatusOK, &sourceExclusions)
			if len(sourceExclusions) != 1 || sourceExclusions[0].StartedAt.IsZero() || sourceExclusions[0].CreatedAt == nil {
				t.Fatal("expected one source category exclusion with both timestamps")
			}

			var exportFS shadowfs.ShadowFS = fs
			if mode.legacy {
				exportFS = restoreLegacyExportFS{ShadowFS: fs}
			}
			export, archiveFiles := exportRestoreRecordings(t, ctx, db, exportFS, sourceID, mode.threshold, mode.format)
			defer export.Close()
			_, sourceDiveFile := restoredRecording(t, ctx, pool, sourceID, diveHash)
			_, sourceRunFile := restoredRecording(t, ctx, pool, sourceID, runHash)
			if sourceDiveFile == sourceRunFile || diveHash == runHash {
				t.Fatal("fixture needs two distinct original records and contents")
			}
			if len(archiveFiles) != 4 {
				t.Fatalf("archive attachments = %d, want two originals and two companions", len(archiveFiles))
			}
			expectedBytes := int64(0)
			expectedSizes := make(map[string]int64)
			parts := make(map[string]bool)
			for fileID, expected := range map[string]struct{ name, hash string }{
				sourceDiveFile: {diveName, diveHash}, sourceRunFile: {runName, runHash},
			} {
				name := "files/activity/" + fileID + "/" + expected.name
				if mode.legacy {
					name = "activity/" + expected.name
				}
				original, ok := archiveFiles[name]
				if !ok || original.hash != expected.hash {
					t.Fatalf("archive original %q does not match its stored source", name)
				}
				companion, ok := archiveFiles[name+".meta"]
				companionHash := sha256.Sum256([]byte(restoreRecordingCompanion(expected.hash)))
				if !ok || companion.hash != hex.EncodeToString(companionHash[:]) {
					t.Fatalf("archive companion %q belongs to a different original", name)
				}
				expectedBytes += original.size
				expectedSizes[expected.hash] = original.size
				parts[original.part], parts[companion.part] = true, true
				if mode.format == gdprartifacts.ArtifactFormatMultipart && original.part == companion.part {
					t.Fatal("multipart fixture did not separate the original and its companion")
				}
			}
			if mode.format == gdprartifacts.ArtifactFormatMultipart && len(parts) != 4 {
				t.Fatalf("file parts = %d, want four actual separately written parts", len(parts))
			}
			index, err := export.OpenDataStream("data/user_files.json")
			mustRestoreNoError(t, err)
			var fileRecords []struct {
				ID       string `json:"id"`
				FileName string `json:"file_name"`
				Status   string `json:"status"`
			}
			mustRestoreNoError(t, json.NewDecoder(index).Decode(&fileRecords))
			mustRestoreNoError(t, index.Close())
			wantNames := map[string]string{sourceDiveFile: diveName, sourceRunFile: runName}
			if len(fileRecords) != len(wantNames) {
				t.Fatalf("exported file records = %d, want 2", len(fileRecords))
			}
			for _, record := range fileRecords {
				name, ok := wantNames[record.ID]
				if !ok || record.FileName != name || record.Status != "active" {
					t.Fatal("export changed the source file identity, display name or status")
				}
				delete(wantNames, record.ID)
			}

			// The real archive contains the expected source exclusion and preserves its ID.
			// Cross-owner archive filtering has a separate auth regression.
			stream, err := export.OpenDataStream("data/best_effort_exclusions.json")
			mustRestoreNoError(t, err)
			var archiveExclusions []database.BestEffortExclusion
			mustRestoreNoError(t, json.NewDecoder(stream).Decode(&archiveExclusions))
			mustRestoreNoError(t, stream.Close())
			if len(archiveExclusions) != 1 {
				t.Fatalf("archiveExclusions length = %d, want 1", len(archiveExclusions))
			}
			if archiveExclusions[0].ActivityID != sourceRun {
				t.Fatal("archiveExclusions[0].ActivityID differs from sourceRun")
			}
			// Only the API joins the activity's start time to the category row.
			wantArchived := sourceExclusions[0]
			wantArchived.StartedAt = time.Time{}
			if !reflect.DeepEqual(archiveExclusions[0], wantArchived) {
				t.Fatal("archive differs from the stored source exclusion")
			}

			result, err := (&dataimport.Engine{DB: pool, ShadowFS: fs}).RunImport(ctx, dataimport.ImportInput{Source: export, TargetUserID: targetID})
			mustRestoreNoError(t, err)
			if result.EntitiesFailed != 0 {
				t.Fatalf("restore failed entities = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
			}
			if result.FilesImported != 2 {
				t.Fatalf("FilesImported = %d, want 2; warnings=%v", result.FilesImported, result.Warnings)
			}
			if result.BytesImported != expectedBytes {
				t.Fatalf("BytesImported = %d, want %d original bytes", result.BytesImported, expectedBytes)
			}
			if identity() != beforeIdentity {
				t.Fatal("target account identity changed")
			}
			targetDive, diveFile := restoredRecording(t, ctx, pool, targetID, diveHash)
			targetRun, runFile := restoredRecording(t, ctx, pool, targetID, runHash)
			if diveFile == runFile || diveFile == sourceDiveFile || runFile == sourceRunFile {
				t.Fatal("restore did not allocate distinct target file identities")
			}
			var targetFileCount int
			mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM user_files WHERE user_id=$1 AND file_type='activity'`, targetID).Scan(&targetFileCount))
			if targetFileCount != 2 {
				t.Fatalf("target activity files = %d, want 2", targetFileCount)
			}
			for fileID, expected := range map[string]struct{ name, hash string }{diveFile: {diveName, diveHash}, runFile: {runName, runHash}} {
				hash := expected.hash
				var name, status string
				var size int64
				var hasSidecar bool
				mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT file_name,status,size_bytes,has_sidecar FROM user_files WHERE id=$1 AND user_id=$2`, fileID, targetID).Scan(&name, &status, &size, &hasSidecar))
				if name != expected.name || status != "active" || size != expectedSizes[hash] || !hasSidecar {
					t.Fatal("restored file metadata differs from its original")
				}
				meta, err := fs.GetCompanion(ctx, targetID, fileID, ".meta")
				mustRestoreNoError(t, err)
				if string(meta) != restoreRecordingCompanion(hash) {
					t.Fatal("restored companion differs from its original")
				}
				rc, err := fs.Get(ctx, targetID, fileID)
				mustRestoreNoError(t, err)
				sum := sha256.New()
				_, copyErr := io.Copy(sum, rc)
				closeErr := rc.Close()
				mustRestoreNoError(t, copyErr)
				mustRestoreNoError(t, closeErr)
				if hex.EncodeToString(sum.Sum(nil)) != hash {
					t.Fatal("restored original bytes differ from their source")
				}
			}

			if targetDive == sourceDive {
				t.Fatal("targetDive unexpectedly equals sourceDive")
			}
			if targetRun == sourceRun {
				t.Fatal("targetRun unexpectedly equals sourceRun")
			}
			var exclusions []database.BestEffortExclusion
			readRestoreResponse(t, router, targetID, "/best-effort-exclusions", http.StatusOK, &exclusions)
			if len(exclusions) != 1 {
				t.Fatalf("exclusions length = %d, want 1", len(exclusions))
			}
			if exclusions[0].ActivityID != targetRun {
				t.Fatal("exclusions[0].ActivityID differs from targetRun")
			}
			if exclusions[0].Category != "dist_1km" {
				t.Fatal("exclusions[0].Category differs from \"dist_1km\"")
			}
			if !exclusions[0].StartedAt.Equal(sourceExclusions[0].StartedAt) {
				t.Fatal("restored exclusion has a different activity start time")
			}

			// Derived tables are intentionally absent immediately after RunImport.
			// A queued job alone is not evidence that these values were restored.
			var beforeDive handler.DiveInfo
			readRestoreResponse(t, router, targetID, "/activities/"+targetDive+"/dive", http.StatusOK, &beforeDive)
			if beforeDive.Settings != nil {
				t.Fatal("beforeDive.Settings must be nil")
			}
			if len(beforeDive.Gases) != 0 {
				t.Fatal("beforeDive.Gases must be empty")
			}
			if beforeDive.Po2Stats != nil {
				t.Fatal("beforeDive.Po2Stats must be nil")
			}
			var beforeEfforts restoreEffortResponse
			readRestoreResponse(t, router, targetID, "/activities/"+targetRun+"/best-efforts", http.StatusOK, &beforeEfforts)
			if len(beforeEfforts.BestEfforts) != 0 {
				t.Fatal("beforeEfforts.BestEfforts must be empty")
			}

			rebuildRestoredRecording(t, ctx, service, fs, targetID, targetDive, diveFile)
			rebuildRestoredRecording(t, ctx, service, fs, targetID, targetRun, runFile)
			mustRestoreNoError(t, bestService.RecalcAll(ctx, targetID, nil))
			var restoredDive handler.DiveInfo
			readRestoreResponse(t, router, targetID, "/activities/"+targetDive+"/dive", http.StatusOK, &restoredDive)
			if restoredDive.Settings == nil {
				t.Fatal("restoredDive.Settings is missing")
			}
			if restoredDive.Settings.ActivityID != targetDive {
				t.Fatal("restoredDive.Settings.ActivityID differs from targetDive")
			}
			restoredDive.Settings.ActivityID = sourceDive
			if len(restoredDive.Gases) != 1 {
				t.Fatalf("restoredDive.Gases length = %d, want 1", len(restoredDive.Gases))
			}
			if restoredDive.Gases[0].ActivityID != targetDive {
				t.Fatal("restoredDive.Gases[0].ActivityID differs from targetDive")
			}
			restoredDive.Gases[0].ActivityID = sourceDive
			if !reflect.DeepEqual(sourceDiveInfo, restoredDive) {
				t.Fatal("restoredDive differs from sourceDiveInfo")
			}
			var restoredZones model.ZoneDistributionResponse
			readRestoreResponse(t, router, targetID, "/activities/"+targetRun+"/zone-distribution", http.StatusOK, &restoredZones)
			if !reflect.DeepEqual(sourceZones, restoredZones) {
				t.Fatal("restoredZones differs from sourceZones")
			}
			var restoredEfforts restoreEffortResponse
			readRestoreResponse(t, router, targetID, "/activities/"+targetRun+"/best-efforts", http.StatusOK, &restoredEfforts)
			if len(restoredEfforts.BestEfforts) == 0 {
				t.Fatal("restoredEfforts.BestEfforts is empty")
			}
			if !reflect.DeepEqual(effortRestoreValues(sourceEfforts), effortRestoreValues(restoredEfforts)) {
				t.Fatal("effortRestoreValues(restoredEfforts) differs from effortRestoreValues(sourceEfforts)")
			}
			for _, effort := range restoredEfforts.BestEfforts {
				if effort.UserID != targetID {
					t.Fatal("effort.UserID differs from targetID")
				}
				if effort.ActivityID != targetRun {
					t.Fatal("effort.ActivityID differs from targetRun")
				}
			}
			if identity() != beforeIdentity {
				t.Fatal("target account identity changed")
			}
			// Both accounts still exist. Neither handler may expose the other's data.
			for _, pair := range [][3]string{{sourceID, targetDive, targetRun}, {targetID, sourceDive, sourceRun}} {
				readRestoreResponse(t, router, pair[0], "/activities/"+pair[1]+"/dive", http.StatusNotFound, nil)
				readRestoreResponse(t, router, pair[0], "/activities/"+pair[2]+"/zone-distribution", http.StatusNotFound, nil)
				var foreign restoreEffortResponse
				readRestoreResponse(t, router, pair[0], "/activities/"+pair[2]+"/best-efforts", http.StatusOK, &foreign)
				if len(foreign.BestEfforts) != 0 {
					t.Fatal("foreign.BestEfforts must be empty")
				}
				if len(foreign.NearMisses) != 0 {
					t.Fatal("foreign.NearMisses must be empty")
				}
			}
			var unchanged []database.BestEffortExclusion
			readRestoreResponse(t, router, sourceID, "/best-effort-exclusions", http.StatusOK, &unchanged)
			if !reflect.DeepEqual(sourceExclusions, unchanged) {
				t.Fatal("restore changed the source exclusions")
			}
		})
	}
}

type restoreEffortResponse struct {
	BestEfforts []database.BestEffortRanked `json:"best_efforts"`
	NearMisses  []json.RawMessage           `json:"near_misses"`
}

func effortRestoreValues(response restoreEffortResponse) map[string]database.BestEffortRanked {
	result := make(map[string]database.BestEffortRanked)
	for _, effort := range response.BestEfforts {
		effort.ID, effort.UserID, effort.ActivityID = "", "", ""
		result[effort.Category] = effort
	}
	return result
}

func mustRestoreNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected restore fixture error: %v", err)
	}
}

func readRestoreResponse(t *testing.T, router http.Handler, userID, path string, status int, value any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(context.WithValue(context.Background(), middleware.UserIDKey, userID))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("response status = %d, want %d: %s", response.Code, status, response.Body.String())
	}
	if value != nil {
		mustRestoreNoError(t, json.Unmarshal(response.Body.Bytes(), value))
	}
}

func importRestoreRecording(t *testing.T, ctx context.Context, service *importer.Service, fs shadowfs.ShadowFS, userID string, dive bool, name string) (string, string) {
	t.Helper()
	raw := restoreRecordingFIT(t, dive)
	parsed, err := fitimport.ParseFIT(bytes.NewReader(raw), name)
	mustRestoreNoError(t, err)
	result, err := service.ProcessActivity(ctx, userID, parsed, raw, importer.ImportMetadata{SourcePlatform: "webui"})
	mustRestoreNoError(t, err)
	if result.Status != "created" {
		t.Fatal("result.Status differs from \"created\"")
	}
	if !result.ShouldPostProcess() {
		t.Fatal("result.ShouldPostProcess() must be true")
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	parent := "activity"
	file, err := fs.Put(ctx, shadowfs.FileEntry{UserID: userID, FileType: "activity", ContentType: "application/vnd.ant.fit", FileName: name, SizeBytes: int64(len(raw)), FileHash: hash, ParentType: &parent, ParentID: &result.ActivityID}, bytes.NewReader(raw))
	mustRestoreNoError(t, err)
	mustRestoreNoError(t, service.PostProcess(ctx, userID, result.ActivityID, parsed, file.ID, "fit", name, result.Origin()))
	mustRestoreNoError(t, fs.PutCompanion(ctx, userID, file.ID, ".meta", []byte(restoreRecordingCompanion(hash))))
	return result.ActivityID, hash
}

func restoreRecordingCompanion(hash string) string { return `{"sha256":"` + hash + `"}` }

func restoredRecording(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID, hash string) (string, string) {
	t.Helper()
	var activityID, fileID string
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT a.id,a.file_id FROM activities a JOIN user_files f ON f.id=a.file_id WHERE a.user_id=$1 AND f.user_id=$1 AND f.file_hash=$2`, userID, hash).Scan(&activityID, &fileID))
	return activityID, fileID
}

func rebuildRestoredRecording(t *testing.T, ctx context.Context, service *importer.Service, fs shadowfs.ShadowFS, userID, activityID, fileID string) {
	t.Helper()
	var filename, format, beforeLink string
	mustRestoreNoError(t, service.DB.Pool.QueryRow(ctx, `SELECT original_filename,original_file_format,file_id FROM activities WHERE id=$1 AND user_id=$2`, activityID, userID).Scan(&filename, &format, &beforeLink))
	if beforeLink != fileID {
		t.Fatal("beforeLink differs from fileID")
	}
	if len(filename) == 0 {
		t.Fatal("filename is empty")
	}
	if format != "fit" {
		t.Fatal("format differs from \"fit\"")
	}
	original, err := fs.Get(ctx, userID, fileID)
	mustRestoreNoError(t, err)
	// Parse the restored original, never the source ActivityData or captured bytes.
	parsed, err := fitimport.ParseFIT(original, filename)
	closeErr := original.Close()
	mustRestoreNoError(t, err)
	mustRestoreNoError(t, closeErr)
	if len(parsed.ImportPendingHash) != 0 {
		t.Fatal("parsed.ImportPendingHash must be empty")
	}
	mustRestoreNoError(t, service.PostProcess(ctx, userID, activityID, parsed, fileID, format, filename))
	var afterName, afterFormat, afterLink string
	mustRestoreNoError(t, service.DB.Pool.QueryRow(ctx, `SELECT original_filename,original_file_format,file_id FROM activities WHERE id=$1 AND user_id=$2`, activityID, userID).Scan(&afterName, &afterFormat, &afterLink))
	if afterName != filename {
		t.Fatal("afterName differs from filename")
	}
	if afterFormat != format {
		t.Fatal("afterFormat differs from format")
	}
	if afterLink != beforeLink {
		t.Fatal("afterLink differs from beforeLink")
	}
}

// Only the obsolete export naming is adapted. All bytes, metadata tables,
// checksums and multipart boundaries still come from the real export pipeline.
type restoreLegacyExportFS struct{ shadowfs.ShadowFS }

func (s restoreLegacyExportFS) StreamExportFiles(ctx context.Context, userID string, sink shadowfs.ExportFileSink) ([]string, error) {
	failed, err := s.ShadowFS.StreamExportFiles(ctx, userID, restoreLegacyExportSink{sink})
	if err != nil {
		return nil, err
	}
	for i, name := range failed {
		failed[i], err = restoreLegacyExportName(name)
		if err != nil {
			return nil, err
		}
	}
	return failed, nil
}

func (s restoreLegacyExportFS) StreamToZip(ctx context.Context, userID string, writer *zip.Writer) ([]string, error) {
	return s.StreamExportFiles(ctx, userID, shadowfs.NewZipExportFileSink(writer))
}

type restoreLegacyExportSink struct{ sink shadowfs.ExportFileSink }

func (s restoreLegacyExportSink) AddExportFile(ctx context.Context, file shadowfs.ExportFile, data io.Reader) error {
	name, err := restoreLegacyExportName(file.ZIPPath)
	if err != nil {
		return err
	}
	file.ZIPPath = name
	return s.sink.AddExportFile(ctx, file, data)
}

func restoreLegacyExportName(name string) (string, error) {
	parts := strings.Split(name, "/")
	if len(parts) == 4 && parts[0] == "files" {
		return parts[1] + "/" + parts[3], nil
	}
	if len(parts) == 5 && parts[0] == "files" && parts[1] == "_versions" {
		return "_versions/" + parts[2] + "/" + parts[4], nil
	}
	return "", fmt.Errorf("unexpected attachment layout in legacy fixture: %q", name)
}

type restoreArchiveEntry struct {
	part string
	hash string
	size int64
}

func inspectRestoreArchive(t *testing.T, ctx context.Context, store gdprartifacts.Store, refs []gdprartifacts.ObjectRef) map[string]restoreArchiveEntry {
	t.Helper()
	entries := make(map[string]restoreArchiveEntry)
	for _, ref := range refs {
		if ref.Role != gdprartifacts.RoleSingleZIP && ref.Role != gdprartifacts.RoleFilesZIP {
			continue
		}
		func() {
			reader, err := store.OpenReaderAt(ctx, ref)
			mustRestoreNoError(t, err)
			defer reader.Close()
			archive, err := zip.NewReader(reader, reader.Size())
			mustRestoreNoError(t, err)
			for _, file := range archive.File {
				if !strings.HasPrefix(file.Name, "files/") && !strings.HasPrefix(file.Name, "activity/") && !strings.HasPrefix(file.Name, "_versions/") {
					continue
				}
				if _, exists := entries[file.Name]; exists {
					t.Fatalf("ambiguous exported attachment %q", file.Name)
				}
				rc, err := file.Open()
				mustRestoreNoError(t, err)
				sum := sha256.New()
				size, copyErr := io.Copy(sum, rc)
				closeErr := rc.Close()
				mustRestoreNoError(t, copyErr)
				mustRestoreNoError(t, closeErr)
				entries[file.Name] = restoreArchiveEntry{part: ref.Name, hash: hex.EncodeToString(sum.Sum(nil)), size: size}
			}
		}()
	}
	return entries
}

func exportRestoreRecordings(t *testing.T, ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, userID string, threshold int64, format gdprartifacts.ArtifactFormat) (dataimport.Source, map[string]restoreArchiveEntry) {
	t.Helper()
	exportCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	store, err := gdprartifacts.NewLocalStore(filepath.Join(t.TempDir(), "exports"), filepath.Join(t.TempDir(), "imports"))
	mustRestoreNoError(t, err)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), GDPRArtifactBackend: "local", GDPRExportMultipartThresholdBytes: threshold, GDPRExportPartTargetBytes: 1, GDPRMultipartMaxParts: 16}
	h := auth.NewHandler(db, cfg, settings.NewStoreForTest(map[string]string{}), &auth.Mailer{}, middleware.NewRateLimiter(exportCtx), exportCtx)
	h.ShadowFS, h.ArtifactStore = fs, store
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/data-export", nil).WithContext(context.WithValue(ctx, middleware.UserIDKey, userID))
	response := httptest.NewRecorder()
	h.DataExport(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("response status = %d, want %d: %s", response.Code, http.StatusAccepted, response.Body.String())
	}
	var start struct {
		JobID string `json:"job_id"`
	}
	mustRestoreNoError(t, json.Unmarshal(response.Body.Bytes(), &start))
	if len(start.JobID) == 0 {
		t.Fatal("start.JobID is empty")
	}
	var rawMeta []byte
	var status string
	var failure *string
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		err := db.Pool.QueryRow(ctx, `SELECT status,error,COALESCE(metadata,'{}'::jsonb) FROM background_jobs WHERE id=$1 AND user_id=$2`, start.JobID, userID).Scan(&status, &failure, &rawMeta)
		mustRestoreNoError(t, err)
		if status == "failed" {
			t.Fatalf("export failure: %v", failure)
		}
		if status == "completed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status != "completed" {
		t.Fatal("status differs from \"completed\"")
	}
	meta, err := gdprartifacts.DecodeJobMetadata(rawMeta)
	mustRestoreNoError(t, err)
	if meta.Artifact == nil {
		t.Fatal("meta.Artifact is missing")
	}
	if meta.Artifact.Format != format {
		t.Fatal("meta.Artifact.Format differs from format")
	}
	var source dataimport.Source
	if format == gdprartifacts.ArtifactFormatSingleZIP {
		if len(meta.Artifact.Objects) != 1 {
			t.Fatalf("meta.Artifact.Objects length = %d, want 1", len(meta.Artifact.Objects))
		}
		source, err = dataimport.NewArtifactZipSource(ctx, store, meta.Artifact.Objects[0])
	} else {
		source, err = dataimport.NewArtifactMultiPartSource(ctx, store, *meta.Artifact)
	}
	mustRestoreNoError(t, err)
	return source, inspectRestoreArchive(t, ctx, store, meta.Artifact.Objects)
}

func restoreRecordingFIT(t *testing.T, dive bool) []byte {
	return makeRestoreFIT(t, dive, false)
}

func makeRestoreFIT(t *testing.T, dive, highRate bool) []byte {
	t.Helper()
	start := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	if dive {
		start = start.Add(24 * time.Hour)
	}
	file := mesgdef.NewFileId(nil)
	file.Type, file.Manufacturer, file.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, start
	messages := []proto.Message{file.ToMesg(nil)}
	session := mesgdef.NewSession(nil)
	session.StartTime, session.Sport = start, typedef.SportRunning
	duration := 375
	if dive {
		duration = 40
		session.Sport, session.SubSport = typedef.SportDiving, typedef.SubSportSingleGasDiving
		settings := mesgdef.NewDiveSettings(nil)
		settings.GfLow, settings.GfHigh, settings.WaterType, settings.WaterDensity = 30, 85, typedef.WaterTypeFresh, 1000
		settings.Po2Warn, settings.Po2Critical, settings.Po2Deco = 140, 160, 160
		gas := mesgdef.NewDiveGas(nil)
		gas.MessageIndex, gas.HeliumContent, gas.OxygenContent, gas.Status = 0, 0, 21, typedef.DiveGasStatusEnabled
		messages = append(messages, settings.ToMesg(nil), gas.ToMesg(nil))
		for i, depth := range []uint32{0, 10000, 20000, 10000, 0} {
			record := mesgdef.NewRecord(nil)
			record.Timestamp, record.Depth, record.Po2 = start.Add(time.Duration(i*10)*time.Second), depth, []uint8{20, 60, 130, 80, 40}[i]
			messages = append(messages, record.ToMesg(nil))
		}
	} else {
		session.TotalDistance = 150000
		for i := 0; i <= duration; i++ {
			record := mesgdef.NewRecord(nil)
			record.Timestamp, record.Distance, record.Speed, record.HeartRate = start.Add(time.Duration(i)*time.Second), uint32(i*400), 4000, 120
			if highRate {
				record.PositionLat, record.PositionLong = 100000000+int32(i*400), 200000000
				if i == 150 || i == 300 {
					messages = append(messages, restoreGPSBurst(record.Timestamp, record.PositionLat+200, record.PositionLong))
				}
			}
			messages = append(messages, record.ToMesg(nil))
		}
	}
	session.Timestamp = start.Add(time.Duration(duration) * time.Second)
	session.TotalElapsedTime, session.TotalTimerTime = uint32(duration*1000), uint32(duration*1000)
	messages = append(messages, session.ToMesg(nil))
	var result bytes.Buffer
	mustRestoreNoError(t, encoder.New(&result).Encode(&proto.FIT{Messages: messages}))
	return result.Bytes()
}
