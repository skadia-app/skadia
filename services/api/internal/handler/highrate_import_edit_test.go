package handler

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

// highRateFIT encodes a ride of n+1 fixes, one per second from start, with an
// extra position halfway between two fixes.
func highRateFIT(t *testing.T, start time.Time, n int) []byte {
	t.Helper()
	file := mesgdef.NewFileId(nil)
	file.Type, file.Manufacturer, file.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, start
	session := mesgdef.NewSession(nil)
	session.Sport, session.StartTime, session.Timestamp, session.TotalElapsedTime = typedef.SportCycling, start, start.Add(time.Duration(n)*time.Second), uint32(n*1000)
	msgs := []proto.Message{file.ToMesg(nil)}
	semi := func(deg float64) int32 { return int32(math.Round(deg * (1 << 31) / 180)) }
	for i := range n + 1 {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = start.Add(time.Duration(i) * time.Second)
		lat := 40 + float64(i)*0.0001
		rec.PositionLat, rec.PositionLong = semi(lat), semi(10)
		msgs = append(msgs, rec.ToMesg(nil))
		if i == n {
			break
		}
		// FIT message 467 records an extra position halfway between fixes.
		msgs = append(msgs, proto.Message{Num: 467, Fields: []proto.Field{
			{FieldBase: &proto.FieldBase{Num: 253, BaseType: basetype.Uint32}, Value: proto.Uint32(uint32(rec.Timestamp.Unix() - 631065600))},
			{FieldBase: &proto.FieldBase{Num: 0, BaseType: basetype.Uint16}, Value: proto.Uint16(0)},
			{FieldBase: &proto.FieldBase{Num: 1, BaseType: basetype.Sint32}, Value: proto.Int32(semi(lat + 0.00005))},
			{FieldBase: &proto.FieldBase{Num: 2, BaseType: basetype.Sint32}, Value: proto.Int32(rec.PositionLong)},
			{FieldBase: &proto.FieldBase{Num: 4, BaseType: basetype.Uint16}, Value: proto.Uint16(500)},
		}})
	}
	msgs = append(msgs, session.ToMesg(nil))
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHighRateFITImportAndEdit(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := insertDedupTestUser(t, ctx, pool)
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	raw := highRateFIT(t, start, 6)
	data, err := fitimport.ParseFIT(bytes.NewReader(raw), "sample.fit")
	if err != nil {
		t.Fatal(err)
	}
	if !data.HasHighRateTrack || len(data.TrackPoints) != 13 {
		t.Fatalf("decoded %d positions", len(data.TrackPoints))
	}
	svc := importer.NewService(db, nil, nil)
	result, err := svc.ProcessActivity(ctx, user, data, raw, importer.ImportMetadata{ConflictStrategy: importer.StrategySkip})
	if err != nil {
		t.Fatal(err)
	}
	id := result.ActivityID
	if err := svc.PostProcess(ctx, user, id, data, "", "fit", "sample.fit"); err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: db}
	edit := editor.Edit{Type: editor.EditTypeGPSOutlierSmooth, Method: "remove", Timestamps: []string{start.Format(time.RFC3339), start.Add(3 * time.Second).Format(time.RFC3339)}}
	if err := h.applySidecarEdits(ctx, id, user, &editor.EditSidecar{Edits: []editor.Edit{edit}}); err != nil {
		t.Fatal(err)
	}
	var high bool
	var count int
	var first, burst, last float64
	if err := pool.QueryRow(ctx, `
  SELECT t.is_high_rate, ST_NPoints(t.track_full), ST_Y(a.start_location),
         ST_Y(ST_PointN(t.track_full, 2)), ST_Y(a.end_location)
  FROM activity_tracks t JOIN activities a ON a.id = t.activity_id
  WHERE a.id = $1`, id).Scan(&high, &count, &first, &burst, &last); err != nil {
		t.Fatal(err)
	}
	if !high || count != 8 || first != data.TrackPoints[2].Lat || burst != data.TrackPoints[3].Lat || last != data.TrackPoints[12].Lat {
		t.Fatalf("edited FIT: high rate %v, %d points, endpoints %v/%v, first burst %v", high, count, first, last, burst)
	}
}

// Import the second device after grouping and rebuild the primary from its
// original recording. The tile must keep showing exactly the primary.
func TestHeatmapOutingImportTrimRestore(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	primary, _ := e.activity(highRateFIT(t, rvtStart, 40))
	e.trQueueRebuild(primary)
	e.srDrain()

	raw := highRateFIT(t, rvtStart.Add(24*time.Hour), 40)
	data, err := fitimport.ParseFIT(bytes.NewReader(raw), "second.fit")
	if err != nil {
		t.Fatal(err)
	}
	svc := importer.NewService(e.h.DB, nil, nil)
	svc.Stage1Deps = e.h.Stage1Deps
	result, err := svc.ProcessActivity(e.ctx, e.userID, data, raw, importer.ImportMetadata{ConflictStrategy: importer.StrategySkip})
	if err != nil {
		t.Fatal(err)
	}
	secondary := result.ActivityID
	if _, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{primary, secondary}, primary, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.PostProcess(e.ctx, e.userID, secondary, data, "", "fit", "second.fit"); err != nil {
		t.Fatal(err)
	}

	reader := mapFixture{t, e.h, e.userID}.boundReader()
	check := func(stage string, points int) {
		t.Helper()
		e.srDrain()
		var tile []byte
		reader.page(`{"center":[10,40.002],"radius_m":30}`, "", 1)
		// Zoom 12 tile containing both synthetic rides.
		if err := e.pool.QueryRow(e.ctx, `SELECT heatmap_lines_mvt(12,2161,1550,json_build_object('user_id',$1::text))`, e.userID).Scan(&tile); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(tile, []byte(primary)) || bytes.Contains(tile, []byte(secondary)) {
			t.Fatalf("%s: wrong device on the map", stage)
		}
		if n := e.srCount(`SELECT count(*) FROM heatmap_lines h JOIN activity_tracks t USING(activity_id)
			WHERE h.user_id=$1 AND ST_OrderingEquals(h.geom,t.track_full)
			  AND (activity_id=$2 OR (activity_id=$3 AND ST_NPoints(h.geom)=$4))`,
			e.userID, secondary, primary, points); n != 2 {
			t.Fatalf("%s: expected one stored line per device at the current length", stage)
		}
	}
	check("import", 81)
	e.ewtTrim(primary, 5, 30)
	check("trim", 51)
	e.ewtDiscard(primary)
	// The trimmed track no longer covers the original interval, so the
	// editor restores one position per second from the recording.
	check("restore", 41)
}
