package shadowfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestArchiveKeepsLinkedActivityOriginal(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		for _, choice := range []string{"0", "1", "-1"} {
			t.Run(target+"/keep="+choice, func(t *testing.T) {
				t.Setenv("LIBRARY_KEEP_VERSIONS", choice)
				t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
				pool := testdb.Open(t)
				ctx := t.Context()

				userID := createShadowFSTestUser(t, pool)
				dir := t.TempDir()
				backend := NewLocalBackend(dir)
				var local, s3 StorageBackend
				if target == "local" {
					local = backend
				} else {
					s3 = backend
				}
				fs := NewUnifiedShadowFS(pool, local, s3, target, dir, NewSchemaRenderer(), resolverTestSettings(t, pool), 0, "skadia-originals", "", "skadia-originals")

				insertAct := func() string {
					id := uuid.NewString()
					start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
					if _, err := pool.Exec(ctx, `
						INSERT INTO activities (id, user_id, sport_type, started_at, ended_at)
						VALUES ($1, $2, 'cycling', $3, $4)`,
						id, userID, start, start.Add(time.Hour)); err != nil {
						t.Fatalf("insert activity: %v", err)
					}
					return id
				}
				putOriginal := func(filename string, payload []byte) FileRecord {
					sum := sha256.Sum256(payload)
					rec, err := fs.Put(ctx, FileEntry{
						UserID:      userID,
						FileType:    "activity",
						ContentType: "application/octet-stream",
						FileName:    filename,
						SizeBytes:   int64(len(payload)),
						FileHash:    hex.EncodeToString(sum[:]),
						Tags: map[string]string{
							"year": "2026", "month": "06", "day": "20",
							"time": uuid.NewString()[:8], "sport": "cycling", "format": "fit",
						},
					}, bytes.NewReader(payload))
					if err != nil {
						t.Fatalf("Put(%s): %v", filename, err)
					}
					return rec
				}

				actX := insertAct()
				actY := insertAct()
				payloadF := []byte("synthetic-shared-f-" + uuid.NewString())
				payloadG := []byte("synthetic-new-g-" + uuid.NewString())
				fileF := putOriginal("f.fit", payloadF)
				fileG := putOriginal("g.fit", payloadG)
				if err := fs.PutCompanion(ctx, userID, fileF.ID, ".meta", []byte(`{"v":1}`)); err != nil {
					t.Fatalf("PutCompanion: %v", err)
				}

				// X and Y share F; X moves to G while Y still links F.
				if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileG.ID, actX); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileF.ID, actY); err != nil {
					t.Fatal(err)
				}

				if err := fs.Archive(ctx, userID, fileF.ID, fileG.ID); err != nil {
					t.Fatalf("Archive(F -> G) while Y links F: %v", err)
				}

				// Y still links F, and F stays active, unchanged, and readable with its companion.
				var yFileID, statusF, pathF string
				var replacedByF *string
				var hasSidecarF bool
				if err := pool.QueryRow(ctx, `SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1`, actY).Scan(&yFileID); err != nil {
					t.Fatal(err)
				}
				if yFileID != fileF.ID {
					t.Fatalf("Y.file_id = %q, want %s", yFileID, fileF.ID)
				}
				if err := pool.QueryRow(ctx, `
					SELECT status, storage_path, replaced_by::text, has_sidecar
					FROM user_files WHERE id = $1 AND user_id = $2`,
					fileF.ID, userID).Scan(&statusF, &pathF, &replacedByF, &hasSidecarF); err != nil {
					t.Fatalf("read F: %v", err)
				}
				if statusF != "active" || pathF != fileF.StoragePath || replacedByF != nil || !hasSidecarF {
					t.Fatalf("F = (status=%q path=%q replaced_by=%v sidecar=%v), want (active, %q, nil, true)",
						statusF, pathF, replacedByF, hasSidecarF, fileF.StoragePath)
				}
				rc, err := fs.Get(ctx, userID, fileF.ID)
				if err != nil {
					t.Fatalf("Get(F): %v", err)
				}
				gotBytes, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil || !bytes.Equal(gotBytes, payloadF) {
					t.Fatalf("read F bytes: err=%v equal=%v", err, bytes.Equal(gotBytes, payloadF))
				}
				meta, err := fs.GetCompanion(ctx, userID, fileF.ID, ".meta")
				if err != nil || string(meta) != `{"v":1}` {
					t.Fatalf("GetCompanion(F) = %q, %v; want {\"v\":1}", string(meta), err)
				}

				// Once Y no longer links F, archiving must still preserve the bytes.
				if _, err := pool.Exec(ctx, `UPDATE activities SET file_id = NULL WHERE id = $1`, actY); err != nil {
					t.Fatal(err)
				}
				if err := fs.Archive(ctx, userID, fileF.ID, fileG.ID); err != nil {
					t.Fatalf("Archive(F -> G) after unlinking Y: %v", err)
				}
				if err := pool.QueryRow(ctx, `SELECT status, replaced_by::text FROM user_files WHERE id = $1`, fileF.ID).Scan(&statusF, &replacedByF); err != nil {
					t.Fatal(err)
				}
				if statusF != "archived" || replacedByF == nil || *replacedByF != fileG.ID {
					t.Fatalf("F = (%q, %v), want (archived, %s)", statusF, replacedByF, fileG.ID)
				}
				rc, err = fs.Get(ctx, userID, fileF.ID)
				if err != nil {
					t.Fatal(err)
				}
				gotBytes, err = io.ReadAll(rc)
				_ = rc.Close()
				if err != nil || !bytes.Equal(gotBytes, payloadF) {
					t.Fatalf("read archived original: %v, equal=%v", err, bytes.Equal(gotBytes, payloadF))
				}
			})
		}
	}
}
