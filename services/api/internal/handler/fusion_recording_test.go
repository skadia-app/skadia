package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// The first recorder contains samples discarded by a trim. A multisport leg
// shares one of those timestamps and a third recorder fills the middle gap.
// The unsampled edges belong to the recording even after FIT replay.
func TestFusionMergedRecordingReplay(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full_recorder_%t", full), func(t *testing.T) {
			f, _ := newFusionSidecarFixture(t)
			ctx := t.Context()
			at := func(minutes int) time.Time { return reprocessFITStart.Add(time.Duration(minutes) * time.Minute) }
			source := func(name string, first, last int) string {
				t.Helper()
				id := insertMinimalActivity(t, f.h.DB, f.userID)
				raw := encodeReprocessRecorderFIT(t, name, nil, typedef.SportCycling, typedef.SportCycling)
				rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{UserID: f.userID, FileType: "activity", FileName: name + ".fit", ContentType: "application/octet-stream"}, bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=$2,file_hash=$3,original_file_format='fit',
    started_at=$4, ended_at=$5,elapsed_time_s=$6,timer_time_s=120 WHERE id=$1`,
					id, rec.ID, fmt.Sprintf("%x", sha256.Sum256(raw)), at(first), at(last), (last-first)*60); err != nil {
					t.Fatal(err)
				}
				return id
			}
			a := source("first", 0, 40)
			b := source("second", 10, 35)
			c := source("third", 16, 23)
			leg := insertMinimalActivity(t, f.h.DB, f.userID)
			if _, err := f.pool.Exec(ctx, "UPDATE activities SET sport_type='multisport' WHERE id=$1", b); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, "UPDATE activities SET parent_id=$2,started_at=$3,ended_at=$4,elapsed_time_s=1500 WHERE id=$1", leg, b, at(10), at(35)); err != nil {
				t.Fatal(err)
			}
			gps := func(m int, lat float64) model.StreamPoint {
				return model.StreamPoint{Time: at(m), Lat: new(lat), Lng: new(3.0), HeartRate: new(int16(140))}
			}
			insertStreams(t, f.h.DB, a, []model.StreamPoint{gps(1, 21), gps(6, 22), gps(30, 22.004), gps(37, 24)})
			insertStreams(t, f.h.DB, leg, []model.StreamPoint{gps(2, 31), gps(6, 32), gps(31, 22.005)})
			insertStreams(t, f.h.DB, c, []model.StreamPoint{{Time: at(19), PowerW: new(int16(232))}})
			if _, err := f.h.DB.ReplaceRecordingRows(ctx, f.userID, a, &model.ActivityData{Events: []model.EventRecord{{Timestamp: at(5), EventType: 4}}}, &model.ActivityData{}, database.RecordingRows{Details: true}); err != nil {
				t.Fatal(err)
			}
			// Model a completed edit landing between preflight and locked reload.
			f.h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
				for _, id := range []string{a, b, c, leg} {
					var acquired bool
					if err := f.pool.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('activity_postprocess:' || $1, 0))`, id).Scan(&acquired); err != nil {
						return nil, err
					}
					if acquired {
						t.Errorf("unlocked recording %s", id)
					}
				}
				end := 20
				if full {
					end = 35
				}
				if _, err := f.pool.Exec(ctx, "UPDATE activities SET started_at=$2,ended_at=$3,elapsed_time_s=$4,timer_time_s=CASE WHEN $5 THEN 0 ELSE 180 END,has_edits=true WHERE id=$1", a, at(5), at(end), (end-5)*60, full); err != nil {
					return nil, err
				}
				return f.pool.Begin(ctx)
			}
			req := FusionMergeRequest{GroupID: mergeTestGroup(t, f.h.DB, f.userID, []string{a, b, c}), Sources: []string{a, b, c}, FieldMap: map[string]string{"gps": "fuse", "hr": a, "power": c}, FitLevel: true}
			rr := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(withUserAndAdmin(ctx, f.userID, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(req)))
			r.Header.Set("Content-Type", "application/json")
			if !full {
				// The attachment must not consume a replacement with an unchanged ID.
				var fileID string
				if err := f.pool.QueryRow(ctx, "SELECT file_id FROM activities WHERE id=$1", b).Scan(&fileID); err != nil {
					t.Fatal(err)
				}
				replacement := encodeReprocessRecorderFIT(t, "replacement", nil, typedef.SportCycling)
				f.fs.mu.Lock()
				f.fs.blobs[fileID] = replacement
				f.fs.mu.Unlock()
			}
			f.h.FusionMerge(rr, r)
			if rr.Code != http.StatusCreated {
				t.Fatalf("merge: %d %s", rr.Code, rr.Body.String())
			}
			var resp fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			shutdown.Cancel(fusionCleanupTask(resp.ID))
			if !full && !strings.Contains(strings.Join(resp.Warnings, " "), "metadata") {
				t.Errorf("missing changed original warning: %v", resp.Warnings)
			}
			f.h.TxFactory = nil
			info, err := f.h.DB.GetActivityReprocessInfo(ctx, resp.ID)
			if err != nil || info == nil || info.FileID == "" || info.FileFormat != "fit" {
				t.Fatalf("attachment %+v, warnings %v: %v", info, resp.Warnings, err)
			}
			f.fs.mu.Lock()
			raw := f.fs.blobs[info.FileID]
			f.fs.mu.Unlock()
			parsed, err := decoder.New(bytes.NewReader(raw)).Decode()
			if err != nil {
				t.Fatal(err)
			}
			var records []*mesgdef.Record
			var session *mesgdef.Session
			var transitions int
			for _, msg := range parsed.Messages {
				switch msg.Num {
				case typedef.MesgNumSession:
					session = mesgdef.NewSession(&msg)
				case typedef.MesgNumRecord:
					records = append(records, mesgdef.NewRecord(&msg))
				case typedef.MesgNumEvent:
					if ev := mesgdef.NewEvent(&msg); ev.Event == typedef.EventTimer {
						if !full || !ev.Timestamp.Equal(at(5)) || ev.EventType != typedef.EventTypeStopAll {
							t.Fatal("unexpected recorder timer transition")
						}
						transitions++
					}
				}
			}
			wantTimer := uint32(basetype.Uint32Invalid)
			count := 3
			if full {
				wantTimer = 0
				count++
				if transitions != 1 {
					t.Errorf("timer transitions = %d, want 1", transitions)
				}
			}
			if session == nil || !session.StartTime.Equal(at(5)) || !session.Timestamp.Equal(at(35)) || session.TotalElapsedTime != 1800000 || session.TotalTimerTime != wantTimer {
				t.Fatalf("session: %+v", session)
			}
			if session.MinHeartRate != 140 {
				t.Fatalf("generated FIT minimum heart rate = %d, want 140", session.MinHeartRate)
			}
			if len(records) != count || !records[0].Timestamp.Equal(at(6)) || records[0].HeartRate != 140 || !records[1].Timestamp.Equal(at(19)) || records[1].Power != 232 || records[1].HeartRate != basetype.Uint8Invalid || !records[count-1].Timestamp.Equal(at(31)) {
				t.Fatalf("unexpected %d records", len(records))
			}
			check := func() {
				t.Helper()
				assertWindow(t, "merged", f.windowState(t, resp.ID), at(5), at(35))
				var timer, minHeartRate *int
				if err := f.pool.QueryRow(ctx, "SELECT timer_time_s,min_heart_rate FROM activities WHERE id=$1", resp.ID).Scan(&timer, &minHeartRate); err != nil || (timer != nil) != full || timer != nil && *timer != 0 {
					t.Fatalf("timer=%v, err=%v", timer, err)
				}
				if minHeartRate == nil || *minHeartRate != 140 {
					t.Fatalf("stored minimum heart rate = %v, want 140", minHeartRate)
				}
				var samples, positions int
				if err := f.pool.QueryRow(ctx, "SELECT count(*),count(lat) FROM activity_streams WHERE activity_id=$1", resp.ID).Scan(&samples, &positions); err != nil || samples != count || positions != count-1 {
					t.Fatalf("samples %d, positions %d, err=%v", samples, positions, err)
				}
			}
			check()
			f.reprocess(t, resp.ID, "streams", "metrics")
			check()
			if _, err := f.pool.Exec(ctx, "UPDATE activities SET original_file_format=NULL WHERE id=$1", resp.ID); err != nil {
				t.Fatal(err)
			}
			f.reprocess(t, resp.ID, "metrics")
			check()
		})
	}
}
