package dataimport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestAccountRestoreSplitStreams(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	db := &database.DB{Pool: pool}
	for _, mode := range []string{"manual", "divided", "changed source", "interrupted", "legacy", "legacy trimmed", "legacy track", "missing file", "database interruption"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			from, to := createTagRestoreTestUser(t, pool), createTagRestoreTestUser(t, pool)
			for _, id := range []string{from, to} {
				mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, id))
			}
			dir := t.TempDir()
			fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
			service := &importer.Service{DB: db, ShadowFS: fs}
			const name = "running.fit"
			divided := mode == "divided" || mode == "interrupted" || mode == "legacy trimmed" || mode == "legacy track"
			raw := makeRestoreFIT(t, false, mode == "legacy track")
			recording, err := fitimport.ParseFIT(bytes.NewReader(raw), name)
			mustRestoreNoError(t, err)
			recording.FileHash = fmt.Sprintf("%x", sha256.Sum256(raw))
			at := func(s int) time.Time { return recording.StartedAt.Add(time.Duration(s) * time.Second) }
			var ids []string
			if divided {
				parts := make([]importer.DividedPart, 3)
				for i, cut := range activityedit.CutAt(at(100), at(250)) {
					parts[i].Recording = new(*recording)
					parts[i].Cut = cut
					parts[i].StravaActivityID = int64(801 + i)
				}
				if mode != "legacy track" {
					parts[1].Trim = &editor.Window{From: new(at(120)), To: new(at(220))}
				}
				res, err := service.ProcessDividedRecording(ctx, from, parts, "fit", name, importer.ImportMetadata{SourcePlatform: "strava", StoreOriginal: func(ctx context.Context) (string, error) {
					file, err := fs.Put(ctx, shadowfs.FileEntry{UserID: from, FileType: "activity", ContentType: "application/vnd.ant.fit", FileName: name, SizeBytes: int64(len(raw)), FileHash: recording.FileHash}, bytes.NewReader(raw))
					if err != nil {
						return "", err
					}
					return file.ID, nil
				}})
				mustRestoreNoError(t, err)
				for _, p := range res.Parts {
					mustRestoreNoError(t, p.Err)
					ids = append(ids, p.ActivityID)
				}
			} else {
				first, _ := importRestoreRecording(t, ctx, service, fs, from, false, name)
				info, err := db.GetActivityReprocessInfo(ctx, first)
				mustRestoreNoError(t, err)
				split := activityedit.Split{
					ActivityID: first, UserID: from, NewID: uuid.NewString(), At: at(100), AtText: at(100).Format(time.RFC3339),
					Timing: &database.RecordingTiming{SourceID: first, Identity: info.ReprocessOriginal, Timing: editor.ParsedTiming(recording)},
				}
				mustRestoreNoError(t, db.WithActivityStreamsLock(ctx, first, func(tx pgx.Tx) error {
					_, _, err := activityedit.SplitTx(ctx, db, tx, split)
					return err
				}))
				ids = []string{first, split.NewID}
				if mode == "changed source" {
					_, err = pool.Exec(ctx, `UPDATE activity_edits SET edit_data=jsonb_set(edit_data,'{source_hash}','"other"') WHERE activity_id=$1`, split.NewID)
					mustRestoreNoError(t, err)
				}
			}
			switch mode {
			case "interrupted":
				_, err = pool.Exec(ctx, `UPDATE activities SET import_pending_hash=$1 WHERE id IN ($2,$3)`, recording.FileHash, ids[0], ids[2])
				mustRestoreNoError(t, err)
			case "legacy", "legacy trimmed", "legacy track":
				_, err = pool.Exec(ctx, `UPDATE activity_edits SET edit_data=edit_data-'source_hash'-'source_file_id'-'source_activity_id'-'part_end' WHERE activity_id=$1 AND edit_type=$2`, ids[1], editor.AuditEditSplit)
				mustRestoreNoError(t, err)
			}
			export, _ := exportRestoreRecordings(t, ctx, db, fs, from, 1<<30, gdprartifacts.ArtifactFormatSingleZIP)
			defer export.Close()
			var storage shadowfs.ShadowFS = fs
			interrupted := &pgconn.PgError{Code: "08006"}
			switch mode {
			case "missing file":
				// Keep the restored file reference, but read from an empty volume.
				empty := t.TempDir()
				reader := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(empty), nil, "local", empty, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
				storage = splitReadFailure{ShadowFS: fs, read: reader.Get}
			case "database interruption":
				storage = splitReadFailure{ShadowFS: fs, read: func(context.Context, string, string) (io.ReadCloser, error) {
					return nil, interrupted
				}}
			}
			result, err := (&dataimport.Engine{DB: pool, ShadowFS: storage}).RunImport(ctx, dataimport.ImportInput{Source: export, TargetUserID: to})
			if mode == "database interruption" {
				if !errors.Is(err, interrupted) {
					t.Fatalf("transient read error lost: %v", err)
				}
				return
			}
			mustRestoreNoError(t, err)
			if result.EntitiesFailed != 0 {
				t.Fatalf("import errors: %+v", result.Errors)
			}
			want := []int{376, 276}
			if divided {
				want = []int{376, 151, 126}
			}
			warning := "No matching original"
			if mode == "missing file" {
				want = []int{0, 0}
				warning = "could not read original for 2 split activities"
			}
			if mode == "changed source" {
				want[1] = 0
			}
			if len(ids) != len(want) {
				t.Fatalf("created %d parts", len(ids))
			}
			for i, id := range ids {
				var restored string
				var hasFile, pending bool
				mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT a.id,a.file_id IS NOT NULL, a.import_pending_hash IS NOT NULL
     FROM activities a JOIN activities old ON old.id=$2 AND a.started_at=old.started_at AND a.ended_at=old.ended_at
     WHERE a.user_id=$1`, to, id).Scan(&restored, &hasFile, &pending))
				if hasFile != (i == 0) {
					t.Errorf("part %d file ownership: %v", i+1, hasFile)
				}
				points, err := db.GetStreamPoints(ctx, restored)
				mustRestoreNoError(t, err)
				if pending != (mode == "interrupted" && i != 1) {
					t.Fatalf("part %d pending: %v", i+1, pending)
				}
				if pending {
					if len(points) != 0 {
						t.Errorf("restored points for unfinished part %d", i+1)
					}
					continue
				}
				if len(points) != want[i] {
					t.Errorf("part %d: %d points, want %d, warnings %v", i+1, len(points), want[i], result.Warnings)
					continue
				}
				if want[i] == 0 {
					if !strings.Contains(strings.Join(result.Warnings, " "), warning) {
						t.Errorf("want warning %q, got %v", warning, result.Warnings)
					}
					continue
				}
				before, err := db.GetStreamPoints(ctx, id)
				mustRestoreNoError(t, err)
				if len(before) != len(points) {
					t.Fatalf("part %d: %d original points", i+1, len(before))
				}
				for j, p := range points {
					if !p.Time.Equal(before[j].Time) || p.HeartRate == nil || *p.HeartRate != 120 {
						t.Fatalf("unexpected point %d of part %d", j, i+1)
					}
				}
				if mode == "legacy track" && i == 1 {
					var highRate bool
					var vertices int
					mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT is_high_rate, ST_NPoints(track_full)
						FROM activity_tracks WHERE activity_id=$1`, restored).Scan(&highRate, &vertices))
					if !highRate || vertices != len(points)+1 {
						t.Errorf("middle track has %d vertices, high rate %v, want only the burst inside its cut", vertices, highRate)
					}
				}
				if (mode == "divided" || mode == "legacy trimmed") && i == 1 {
					mustRestoreNoError(t, db.WithActivityStreamsLock(ctx, restored, func(tx pgx.Tx) error {
						discarded, _, err := activityedit.DiscardTrimsTx(ctx, db, tx, restored, to)
						if err == nil && !discarded {
							return fmt.Errorf("trim missing after restore")
						}
						return err
					}))
					a, err := db.GetActivity(ctx, restored)
					mustRestoreNoError(t, err)
					if a == nil || !a.StartedAt.Equal(at(100)) || a.EndedAt == nil || !a.EndedAt.Equal(at(250)) {
						t.Error("discard did not recover the complete middle part")
					}
				}
			}
		})
	}
}

// One sub-second position between two consecutive record messages.
func restoreGPSBurst(at time.Time, lat, lng int32) proto.Message {
	return proto.Message{Num: 467, Fields: []proto.Field{
		{FieldBase: &proto.FieldBase{Num: 253, BaseType: basetype.Uint32}, Value: proto.Uint32(uint32(at.Unix() - 631065600))},
		{FieldBase: &proto.FieldBase{Num: 0, BaseType: basetype.Uint16}, Value: proto.Uint16(0)},
		{FieldBase: &proto.FieldBase{Num: 1, BaseType: basetype.Sint32}, Value: proto.Int32(lat)},
		{FieldBase: &proto.FieldBase{Num: 2, BaseType: basetype.Sint32}, Value: proto.Int32(lng)},
		{FieldBase: &proto.FieldBase{Num: 4, BaseType: basetype.Uint16}, Value: proto.Uint16(500)},
	}}
}

type splitReadFailure struct {
	shadowfs.ShadowFS
	read func(context.Context, string, string) (io.ReadCloser, error)
}

func (s splitReadFailure) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	return s.read(ctx, userID, fileID)
}
