package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func TestFusionFITSessionMetrics(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		calories                   *int
		aerobic                    *float64
		anaerobic                  *float64
		wantCalories               uint16
		wantAerobic, wantAnaerobic uint8
		wantError                  bool
	}{
		{name: "missing", wantCalories: basetype.Uint16Invalid, wantAerobic: basetype.Uint8Invalid, wantAnaerobic: basetype.Uint8Invalid},
		{name: "recorded zero", calories: new(0), aerobic: new(0.0), anaerobic: new(0.0)},
		{name: "selected values", calories: new(650), aerobic: new(3.2), anaerobic: new(1.7), wantCalories: 650, wantAerobic: 32, wantAnaerobic: 17},
		{name: "largest representable", calories: new(65534), aerobic: new(25.4), anaerobic: new(25.4), wantCalories: 65534, wantAerobic: 254, wantAnaerobic: 254},
		{name: "negative calories", calories: new(-1), wantError: true},
		{name: "calorie sentinel", calories: new(65535), wantError: true},
		{name: "effect sentinel", aerobic: new(25.5), wantError: true},
		{name: "fractional effect", aerobic: new(3.25), wantError: true},
		{name: "negative effect", anaerobic: new(-0.1), wantError: true},
		{name: "nan effect", aerobic: new(math.NaN()), wantError: true},
		{name: "infinite effect", anaerobic: new(math.Inf(1)), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message, err := buildFusionFITSession(&model.Activity{
				StartedAt: reprocessFITStart, EndedAt: new(reprocessFITStart.Add(time.Minute)), SportType: "cycling",
				TotalCalories: tc.calories, AerobicTrainingEffect: tc.aerobic, AnaerobicTrainingEffect: tc.anaerobic,
			})
			if tc.wantError {
				if err == nil {
					t.Fatal("accepted a lossy replacement session")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			session := mesgdef.NewSession(&message)
			if session.TotalCalories != tc.wantCalories || session.TotalTrainingEffect != tc.wantAerobic || session.TotalAnaerobicTrainingEffect != tc.wantAnaerobic {
				t.Fatalf("session metrics = %d/%d/%d, want %d/%d/%d", session.TotalCalories, session.TotalTrainingEffect, session.TotalAnaerobicTrainingEffect, tc.wantCalories, tc.wantAerobic, tc.wantAnaerobic)
			}
		})
	}
}

func TestFusionFITSessionMinHeartRate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		value     *int
		want      uint8
		wantError bool
	}{
		{name: "missing", want: basetype.Uint8Invalid},
		{name: "recorded zero", value: new(0), want: 0},
		{name: "selected minimum", value: new(130), want: 130},
		{name: "merged minimum", value: new(140), want: 140},
		{name: "largest representable", value: new(254), want: 254},
		{name: "negative", value: new(-1), wantError: true},
		{name: "invalid sentinel", value: new(255), wantError: true},
		{name: "out of range", value: new(300), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message, err := buildFusionFITSession(&model.Activity{
				StartedAt: reprocessFITStart, EndedAt: new(reprocessFITStart.Add(time.Minute)), SportType: "cycling",
				MinHeartRate: tc.value,
			})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "minimum heart rate") {
					t.Fatalf("accepted unrepresentable minimum heart rate: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			identity := mesgdef.NewFileId(nil)
			identity.Type = typedef.FileActivity
			identity.TimeCreated = reprocessFITStart
			var buf bytes.Buffer
			if err := encoder.New(&buf).Encode(&proto.FIT{Messages: []proto.Message{identity.ToMesg(nil), message}}); err != nil {
				t.Fatal(err)
			}
			file, err := decoder.New(bytes.NewReader(buf.Bytes())).Decode()
			if err != nil {
				t.Fatal(err)
			}
			var session *mesgdef.Session
			for _, msg := range file.Messages {
				if msg.Num == typedef.MesgNumSession {
					session = mesgdef.NewSession(&msg)
				}
			}
			if session == nil || session.MinHeartRate != tc.want {
				t.Fatalf("decoded minimum heart rate: session=%+v, want %d", session, tc.want)
			}
		})
	}
}

func TestFusionFITSessionMetadataSurvivesMetricsReplay(t *testing.T) {
	for _, tc := range []struct {
		name           string
		originals      bool
		omittedSession bool
		conflictingVO2 bool
	}{
		{name: "without original FIT"},
		{name: "with conflicting original FIT", originals: true},
		{name: "unrepresented session field", omittedSession: true},
		{name: "conflicting donor VO2max", originals: true, conflictingVO2: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newFusionSidecarFixture(t)
			ctx := t.Context()
			a := insertMinimalActivity(t, f.h.DB, f.userID)
			b := insertMinimalActivity(t, f.h.DB, f.userID)
			setFusionTestWindows(t, f.h.DB, reprocessFITStart, a, b)
			// The richest source chooses calories/aerobic; anaerobic is filled
			// from the other source. These are deliberately not the FIT donors.
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET title='Selected recording',description='Selected session metadata',
				total_calories=650,aerobic_training_effect=3.2,num_laps=1,total_work_j=42000 WHERE id=$1`, a); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET total_calories=999,aerobic_training_effect=4.8,anaerobic_training_effect=0 WHERE id=$1`, b); err != nil {
				t.Fatal(err)
			}
			if tc.omittedSession {
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET avg_step_length_mm=734.5 WHERE id=$1`, a); err != nil {
					t.Fatal(err)
				}
			}
			insertStreams(t, f.h.DB, a, []model.StreamPoint{{Time: reprocessFITStart, HeartRate: new(int16(130)), AltitudeM: new(500.0)}, {Time: reprocessFITStart.Add(time.Minute), HeartRate: new(int16(140)), AltitudeM: new(502.0)}})
			insertStreams(t, f.h.DB, b, []model.StreamPoint{{Time: reprocessFITStart, PowerW: new(int16(200))}, {Time: reprocessFITStart.Add(time.Minute), PowerW: new(int16(210))}})
			if tc.originals {
				vo2 := 42.7
				if tc.conflictingVO2 {
					vo2 = 43.7
				}
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET vo2max_ml_kg_min=$2 WHERE id=$1`, a, vo2); err != nil {
					t.Fatal(err)
				}
				for donor, id := range []string{a, b} {
					raw := encodeReprocessRecorderFIT(t, "Recorder", nil, typedef.SportCycling)
					file, err := decoder.New(bytes.NewReader(raw)).Decode()
					if err != nil {
						t.Fatal(err)
					}
					for i := range file.Messages {
						if file.Messages[i].Num == typedef.MesgNumFileId {
							identity := mesgdef.NewFileId(&file.Messages[i])
							identity.Manufacturer = typedef.ManufacturerGarmin
							identity.SerialNumber = uint32(12345 + donor)
							identity.ProductName = "Donor recorder"
							file.Messages[i] = identity.ToMesg(nil)
						}
						if file.Messages[i].Num == typedef.MesgNumSession {
							session := mesgdef.NewSession(&file.Messages[i])
							session.TotalCalories, session.TotalTrainingEffect, session.TotalAnaerobicTrainingEffect = 1200, 49, 48
							file.Messages[i] = session.ToMesg(nil)
						}
					}
					met := mesgdef.NewMaxMetData(nil)
					met.Vo2Max = 427
					file.Messages = append(file.Messages, met.ToMesg(nil))
					var buf bytes.Buffer
					if err := encoder.New(&buf).Encode(file); err != nil {
						t.Fatal(err)
					}
					raw = buf.Bytes()
					rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{UserID: f.userID, FileType: "activity", FileName: "recorder.fit", ContentType: "application/octet-stream"}, bytes.NewReader(raw))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=$2,file_hash=$3,original_file_format='fit' WHERE id=$1`, id, rec.ID, fmt.Sprintf("%x", sha256.Sum256(raw))); err != nil {
						t.Fatal(err)
					}
				}
			}
			req := FusionMergeRequest{GroupID: mergeTestGroup(t, f.h.DB, f.userID, []string{a, b}), Sources: []string{a, b}, FieldMap: map[string]string{"hr": a, "power": b, "altitude": a}, FitLevel: true}
			r := httptest.NewRequestWithContext(withUserAndAdmin(ctx, f.userID, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(req)))
			r.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			f.h.FusionMerge(rr, r)
			if rr.Code != http.StatusCreated {
				t.Fatalf("merge: %d %s", rr.Code, rr.Body.String())
			}
			var result fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			shutdown.Cancel(fusionCleanupTask(result.ID))
			shutdown.Cancel("fusion-analytics-refresh:merge:" + result.ID)
			unlock, err := f.h.DB.AcquireActivityPostProcessLocks(ctx, []string{result.ID})
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			check := func() {
				t.Helper()
				var calories, minHeartRate *int
				var aerobic, anaerobic *float64
				var source, device *string
				var altitude *float32
				var laps, work *int32
				if err := f.pool.QueryRow(ctx, `SELECT total_calories,aerobic_training_effect,anaerobic_training_effect,source,source_device,min_heart_rate,avg_altitude_m,num_laps,total_work_j FROM activities WHERE id=$1`, result.ID).Scan(&calories, &aerobic, &anaerobic, &source, &device, &minHeartRate, &altitude, &laps, &work); err != nil {
					t.Fatal(err)
				}
				if calories == nil || *calories != 650 || aerobic == nil || *aerobic != 3.2 || anaerobic == nil || *anaerobic != 0 {
					t.Fatalf("selected session values changed: calories=%v aerobic=%v anaerobic=%v", calories, aerobic, anaerobic)
				}
				if minHeartRate == nil || *minHeartRate != 130 {
					t.Fatalf("selected minimum heart rate changed: %v", minHeartRate)
				}
				if altitude == nil || *altitude != 501 || laps == nil || *laps != 1 || work == nil || *work != 42000 {
					t.Fatalf("selected session values changed: altitude=%v laps=%v work=%v", altitude, laps, work)
				}
				if source == nil || *source != "fusion" || device != nil {
					t.Fatalf("fusion attributed to a donor: source=%v device=%v", source, device)
				}
			}
			check()
			info, err := f.h.DB.GetActivityReprocessInfo(ctx, result.ID)
			if err != nil || info == nil {
				t.Fatalf("load merged activity: info=%+v err=%v", info, err)
			}
			if tc.omittedSession || tc.conflictingVO2 {
				if info.FileID != "" || !strings.Contains(strings.Join(result.Warnings, " "), "FIT file could not be attached") {
					t.Fatalf("lossy replacement did not leave a visible attachment warning: info=%+v warnings=%v", info, result.Warnings)
				}
				var stepLength, vo2 *float32
				if err := f.pool.QueryRow(ctx, `SELECT avg_step_length_mm,vo2max_ml_kg_min FROM activities WHERE id=$1`, result.ID).Scan(&stepLength, &vo2); err != nil {
					t.Fatal(err)
				}
				if tc.omittedSession && (stepLength == nil || *stepLength != 734.5) || tc.conflictingVO2 && (vo2 == nil || *vo2 != 43.7) {
					t.Fatalf("fusion lost stored session fields: step length=%v vo2max=%v", stepLength, vo2)
				}
				return
			}
			if info.FileID == "" {
				t.Fatalf("generated original missing: info=%+v warnings=%v", info, result.Warnings)
			}
			original, err := f.h.loadRecomputeOriginal(ctx, result.ID, f.userID)
			if err != nil {
				t.Fatal(err)
			}
			if data := original.data; !data.TotalCaloriesValid || data.TotalCalories != 650 || !data.AerobicTrainingEffectValid || data.AerobicTrainingEffect != 3.2 || !data.AnaerobicTrainingEffectValid || data.AnaerobicTrainingEffect != 0 {
				t.Fatal("generated FIT did not preserve the selected session values")
			}
			if !original.data.MinHeartRateValid || original.data.MinHeartRate != 130 {
				t.Fatalf("generated FIT minimum heart rate = %d, valid=%t, want 130", original.data.MinHeartRate, original.data.MinHeartRateValid)
			}
			if data := original.data; data.AvgAltitudeM == nil || *data.AvgAltitudeM != 501 || data.NumLaps == nil || *data.NumLaps != 1 || data.TotalWorkJ == nil || *data.TotalWorkJ != 42000 {
				t.Fatalf("generated FIT changed selected session values: altitude=%v laps=%v work=%v", data.AvgAltitudeM, data.NumLaps, data.TotalWorkJ)
			}
			if tc.originals && (original.data.Source != "Garmin" || original.data.SourceDevice != "Donor recorder" || original.data.Vo2MaxMlKgMin == nil || *original.data.Vo2MaxMlKgMin != 42.7) {
				t.Fatalf("test donor did not supply independent parse evidence: source=%q device=%q VO2max=%v", original.data.Source, original.data.SourceDevice, original.data.Vo2MaxMlKgMin)
			}
			if err := f.h.reprocessActivity(ctx, result.ID, f.userID, map[string]bool{"metrics": true}, 0, false, nil); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}

func TestFusionFITAttachmentRefusesMissingSessionMetadata(t *testing.T) {
	for _, value := range []float64{0, 734.5} {
		t.Run(fmt.Sprintf("stored_%g", value), func(t *testing.T) {
			f := newEditWindowFixture(t)
			id := insertMinimalActivity(t, f.h.DB, f.userID)
			if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET avg_step_length_mm=$2 WHERE id=$1`, id, value); err != nil {
				t.Fatal(err)
			}
			act, err := f.h.DB.GetActivity(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err = f.h.fitLevelMerge(ctx, fusionFinalizeParams{userID: f.userID, merged: act})
			if err == nil || !strings.Contains(err.Error(), "avg_step_length_mm") {
				t.Fatalf("accepted replacement which would clear stored session metadata: %v", err)
			}
			var fileID *string
			var stored *float64
			if err := f.pool.QueryRow(ctx, `SELECT file_id,avg_step_length_mm FROM activities WHERE id=$1`, id).Scan(&fileID, &stored); err != nil || fileID != nil || stored == nil || *stored != value {
				t.Fatalf("refusal changed original or metadata: file=%v value=%v err=%v", fileID, stored, err)
			}
			var files int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM user_files WHERE parent_id=$1`, id).Scan(&files); err != nil || files != 0 {
				t.Fatalf("refusal stored replacement files: count=%d err=%v", files, err)
			}
		})
	}
}

func TestFusionFITRawMovingTimeReplay(t *testing.T) {
	for _, tc := range []struct {
		name      string
		raw       float64
		effective int
		wantError bool
	}{
		{name: "fractional device time", raw: 1200.501, effective: 1201},
		{name: "recorded zero", raw: 0, effective: 0},
		{name: "disagreeing effective time", raw: 1200.5, effective: 1000, wantError: true},
		{name: "submillisecond device time", raw: 1200.0004, effective: 1200, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEditWindowFixture(t)
			ctx := t.Context()
			id := insertMinimalActivity(t, f.h.DB, f.userID)
			setFusionTestWindows(t, f.h.DB, reprocessFITStart, id)
			insertStreams(t, f.h.DB, id, []model.StreamPoint{
				{Time: reprocessFITStart, HeartRate: new(int16(130))},
				{Time: reprocessFITStart.Add(time.Minute), HeartRate: new(int16(140))},
			})
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET total_moving_time_s=$2,moving_time_s=$3 WHERE id=$1`, id, tc.raw, tc.effective); err != nil {
				t.Fatal(err)
			}
			act, err := f.h.DB.GetActivity(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.h.fitLevelMerge(ctx, fusionFinalizeParams{userID: f.userID, merged: act})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "raw and effective moving time") {
					t.Fatalf("accepted unrepresentable raw/effective moving time: %v", err)
				}
				var fileID *string
				var raw float32
				var effective int
				if err := f.pool.QueryRow(ctx, `SELECT file_id,total_moving_time_s,moving_time_s FROM activities WHERE id=$1`, id).Scan(&fileID, &raw, &effective); err != nil || fileID != nil || raw != float32(tc.raw) || effective != tc.effective {
					t.Fatalf("refusal changed file or movement: file=%v raw=%g effective=%d err=%v", fileID, raw, effective, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			original, err := f.h.loadRecomputeOriginal(ctx, id, f.userID)
			if err != nil {
				t.Fatal(err)
			}
			if original.data.TotalMovingTimeS == nil || *original.data.TotalMovingTimeS != tc.raw || original.data.ExportedMovingTimeS == nil || *original.data.ExportedMovingTimeS != tc.effective {
				t.Fatalf("generated file changed raw/effective movement: %v / %v", original.data.TotalMovingTimeS, original.data.ExportedMovingTimeS)
			}
			f.reprocess(t, id, "metrics")
			var raw float32
			if err := f.pool.QueryRow(ctx, `SELECT total_moving_time_s FROM activities WHERE id=$1`, id).Scan(&raw); err != nil || raw != float32(tc.raw) {
				t.Fatalf("metrics replay changed raw movement: raw=%g err=%v", raw, err)
			}
		})
	}
}

func TestFusionFITReplayDoesNotTrustFileOriginMarker(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	// The generated-file marker is valid, but this activity was not fused.
	id := f.importedFile(t, "fit", encodeReprocessRecorderFIT(t, "Skadia", nil, typedef.SportCycling))
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET source='Unrelated importer',source_device='Old device' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	f.reprocess(t, id, "metrics")
	var source, device *string
	if err := f.pool.QueryRow(ctx, `SELECT source,source_device FROM activities WHERE id=$1`, id).Scan(&source, &device); err != nil || source != nil || device == nil || *device != "Skadia" {
		t.Fatalf("ordinary FIT unexpectedly kept old origin: source=%v device=%v err=%v", source, device, err)
	}
}
