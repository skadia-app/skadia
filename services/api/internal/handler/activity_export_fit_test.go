package handler

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityFITExportPreservesRecordAndSessionValues(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	elapsed, moving, distance, speed := 30, 25, 125.5, 5.5
	activity := &model.Activity{StartedAt: at, SportType: "cycling", ElapsedTimeS: &elapsed, MovingTimeS: &moving, TimerTimeS: new(27), DistanceM: &distance}
	streams := []model.StreamPoint{{Time: at}, {Time: at.Add(time.Second), DistanceM: &distance, SpeedMS: &speed}}
	rec := httptest.NewRecorder()
	exportFIT(rec, activity, streams)
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("content type = %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "activity-2026-01-02.fit") {
		t.Fatalf("disposition = %q", got)
	}
	file, err := decoder.New(bytes.NewReader(rec.Body.Bytes())).Decode()
	if err != nil {
		t.Fatal(err)
	}
	want := []typedef.MesgNum{typedef.MesgNumFileId, typedef.MesgNumRecord, typedef.MesgNumRecord, typedef.MesgNumSession, typedef.MesgNumActivity}
	if len(file.Messages) != len(want) {
		t.Fatalf("message count = %d, want %d", len(file.Messages), len(want))
	}
	for i, num := range want {
		if file.Messages[i].Num != num {
			t.Fatalf("message %d = %v, want %v", i, file.Messages[i].Num, num)
		}
	}
	point := mesgdef.NewRecord(&file.Messages[2])
	if point.DistanceScaled() != distance || point.EnhancedSpeedScaled() != speed || !point.Timestamp.Equal(streams[1].Time) {
		t.Fatalf("record values = %+v", point)
	}
	session := mesgdef.NewSession(&file.Messages[3])
	if session.TotalElapsedTime != 30000 || session.TotalTimerTime != 27000 || session.TotalDistance != 12550 || session.Sport != typedef.SportCycling {
		t.Fatalf("session values = %+v", session)
	}
	if wrapper := mesgdef.NewActivity(&file.Messages[4]); wrapper.NumSessions != 1 {
		t.Fatalf("session count = %d", wrapper.NumSessions)
	}
}

func TestActivityMultiSessionFITExportFallsBackToParent(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	parent := &model.Activity{StartedAt: at, SportType: "multisport"}
	rec := httptest.NewRecorder()
	exportMultiSessionFIT(context.Background(), rec, parent, nil, nil)
	file, err := decoder.New(bytes.NewReader(rec.Body.Bytes())).Decode()
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Messages) != 3 || file.Messages[1].Num != typedef.MesgNumSession || file.Messages[2].Num != typedef.MesgNumActivity {
		t.Fatalf("fallback messages = %+v", file.Messages)
	}
	if session := mesgdef.NewSession(&file.Messages[1]); !session.StartTime.Equal(at) || session.Sport != typedef.SportGeneric {
		t.Fatalf("fallback session = %+v", session)
	}
	if wrapper := mesgdef.NewActivity(&file.Messages[2]); wrapper.NumSessions != 1 {
		t.Fatalf("session count = %d", wrapper.NumSessions)
	}
}

func TestActivityFITExportRetainsSportProfile(t *testing.T) {
	a := &model.Activity{SportType: "cycling", StartedAt: editWindowBase, ElapsedTimeS: new(1200), FitSportID: new(int16(typedef.SportCycling)), FitSubSportID: new(int16(typedef.SubSportEBikeMountain))}
	message := buildFITSession(a)
	got := mesgdef.NewSession(&message)
	if got.SubSport != typedef.SubSportEBikeMountain || got.Sport != typedef.SportCycling {
		t.Fatalf("changed sport tuple %v/%v", got.Sport, got.SubSport)
	}
}
