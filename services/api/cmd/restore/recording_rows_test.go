package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestRestoreOneRecordedZonesAndEvents(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	start := time.Date(2032, 3, 4, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	header := mesgdef.NewFileId(nil)
	header.Type, header.Manufacturer, header.TimeCreated = typedef.FileActivity, typedef.ManufacturerDevelopment, start
	msgs := []proto.Message{header.ToMesg(nil)}
	for _, at := range []time.Time{start, end} {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp, rec.HeartRate = at, 120
		msgs = append(msgs, rec.ToMesg(nil))
	}
	event := mesgdef.NewEvent(nil)
	event.Timestamp, event.Event, event.EventType = end, typedef.EventLap, typedef.EventTypeStopAll
	lap := mesgdef.NewLap(nil)
	lap.StartTime, lap.Timestamp = start, end
	lap.SetMessageIndex(0)
	lap.SetTotalElapsedTimeScaled(60)
	segment := mesgdef.NewSegmentLap(nil)
	segment.StartTime, segment.Timestamp = start, end
	segment.SetMessageIndex(0)
	segment.TotalElapsedTime = 60000
	msgs = append(msgs, event.ToMesg(nil), lap.ToMesg(nil), segment.ToMesg(nil), segment.ToMesg(nil))
	for _, kind := range []typedef.MesgNum{typedef.MesgNumSession, typedef.MesgNumLap, typedef.MesgNumSegmentLap} {
		z := mesgdef.NewTimeInZone(nil)
		z.SetReferenceMesg(kind).SetReferenceIndex(0).SetTimeInHrZone([]uint32{60000})
		msgs = append(msgs, z.ToMesg(nil))
	}
	session := mesgdef.NewSession(nil)
	session.StartTime, session.Timestamp, session.Sport = start, end, typedef.SportCycling
	session.SetTotalElapsedTimeScaled(60)
	session.SetTotalTimerTimeScaled(60)
	msgs = append(msgs, session.ToMesg(nil))
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "zones.fit")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	status, id, err := restoreOne(ctx, db, user, sidecar.MetaFile{}, path, user+"/zones.fit", int64(buf.Len()), fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), "application/vnd.ant.fit", importer.StrategySkip, nil)
	if err != nil || status != "OK" {
		t.Fatalf("restore = %q, %v", status, err)
	}
	var restored bool
	err = db.Pool.QueryRow(ctx, `SELECT count(*)=3 AND count(lap_id)=1 AND count(segment_lap_id)=1
 AND (SELECT count(*) FROM activity_segment_laps WHERE activity_id=$1)=2
 AND EXISTS(SELECT FROM activity_events WHERE activity_id=$1)
 FROM activity_time_in_zone WHERE activity_id=$1 AND seconds=60`, id).Scan(&restored)
	if err != nil || !restored {
		t.Fatalf("incomplete zones or events: %v", err)
	}
}
