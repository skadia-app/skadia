package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Tests of the effective laps, splits and segment laps of the API, on the
// synthetic hike of recompute_value_totals_test.go encoded with device
// laps and splits.

// rvtLapCuts are the lap boundaries (seconds from the start) of four laps
// tiling the hike.
var rvtLapCuts = []int{0, 900, 1900, 2750, rvtDurationS}

// rvtFITLaps encodes the hike like rvtFIT and adds four device laps tiling
// it and two interval splits (device distance 500 m / 400 m each).
func rvtFITLaps(t *testing.T, sessionDistM float64) []byte {
	t.Helper()
	pts, _ := rvtTrack()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = rvtStart
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for _, p := range pts {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = p.t
		rec.SetPositionLatDegrees(p.lat)
		rec.SetPositionLongDegrees(p.lng)
		rec.SetEnhancedAltitudeScaled(p.alt)
		rec.SetDistanceScaled(p.dist)
		rec.SetEnhancedSpeedScaled(p.speed)
		rec.GpsAccuracy = 4
		msgs = append(msgs, rec.ToMesg(nil))
	}
	at := func(s int) time.Time { return rvtStart.Add(time.Duration(s) * time.Second) }
	for i := range len(rvtLapCuts) - 1 {
		dur := rvtLapCuts[i+1] - rvtLapCuts[i]
		l := mesgdef.NewLap(nil)
		l.MessageIndex = typedef.MessageIndex(i)
		l.StartTime = at(rvtLapCuts[i])
		l.Timestamp = at(rvtLapCuts[i+1])
		l.TotalElapsedTime = uint32(dur * 1000)
		l.TotalTimerTime = uint32(dur * 1000)
		l.TotalDistance = 500 * 100
		l.EnhancedAvgSpeed = uint32(math.Round(500.0 / float64(dur) * 1000))
		l.EnhancedMaxSpeed = 9500
		l.AvgHeartRate = 120
		msgs = append(msgs, l.ToMesg(nil))
	}
	for i, c := range [][2]int{{0, 700}, {700, 1500}} {
		dur := c[1] - c[0]
		s := mesgdef.NewSplit(nil)
		s.MessageIndex = typedef.MessageIndex(i)
		s.SplitType = typedef.SplitTypeIntervalActive
		s.StartTime = at(c[0])
		s.EndTime = at(c[1])
		s.TotalElapsedTime = uint32(dur * 1000)
		s.TotalTimerTime = uint32(dur * 1000)
		s.TotalDistance = 400 * 100
		s.AvgSpeed = uint32(math.Round(400.0 / float64(dur) * 1000))
		msgs = append(msgs, s.ToMesg(nil))
	}
	s := mesgdef.NewSession(nil)
	s.StartTime = rvtStart
	s.Timestamp = rvtStart.Add(rvtDurationS * time.Second)
	s.Sport = typedef.SportHiking
	s.SetTotalElapsedTimeScaled(rvtDurationS)
	s.SetTotalTimerTimeScaled(rvtDurationS - rvtStopS)
	s.SetTotalDistanceScaled(sessionDistM)
	s.SetTotalAscent(300)
	s.SetTotalDescent(300)
	msgs = append(msgs, s.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// detailsReq requests one detail route of an activity as userID.
func (e *rvtEnv) detailsReq(userID, id, route string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}/laps", e.h.GetLaps)
	r.Get("/api/v1/activities/{id}/splits", e.h.GetSplits)
	r.Get("/api/v1/activities/{id}/segment-laps", e.h.HandleGetActivitySegmentLaps)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/"+route, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// lapsActivity imports the hike with laps and splits.
func (e *rvtEnv) lapsActivity(sessionDistM float64) string {
	e.t.Helper()
	id, _ := e.activity(rvtFITLaps(e.t, sessionDistM))
	e.reprocess(id, "details")
	return id
}

func TestDetailsAPI_EffectiveLapsAndSplits(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id := e.lapsActivity(rvtRound(total * 0.5))
	if r, _ := e.row(id, "distance"); rvtStr(r.Source) != "gps" {
		t.Fatalf("distance source %s, want gps", rvtStr(r.Source))
	}
	c := e.cols(id)

	rec := e.detailsReq(e.userID, id, "laps")
	if rec.Code != http.StatusOK {
		t.Fatalf("laps: %d %s", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-Derived-Fields"); h != "distance_m,avg_speed_ms,max_speed_ms" {
		t.Fatalf("laps X-Derived-Fields %q", h)
	}
	var laps []model.LapResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &laps); err != nil {
		t.Fatalf("decode laps: %v", err)
	}
	if len(laps) != 4 {
		t.Fatalf("%d laps, want 4", len(laps))
	}
	sum := 0.0
	for _, l := range laps {
		if l.TotalDistanceM == nil || *l.TotalDistanceM == 500 || l.AvgHeartRate == nil || *l.AvgHeartRate != 120 {
			t.Fatalf("lap %d: %+v", l.MessageIndex, l)
		}
		sum += *l.TotalDistanceM
	}
	if math.Abs(sum-*c.DistanceM) > 1e-6**c.DistanceM {
		t.Fatalf("lap distances sum to %v, activity distance %v", sum, *c.DistanceM)
	}

	rec = e.detailsReq(e.userID, id, "splits")
	if rec.Code != http.StatusOK {
		t.Fatalf("splits: %d %s", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-Derived-Fields"); h == "" {
		t.Fatal("splits without X-Derived-Fields")
	}
	var body struct {
		Splits []model.SplitResponse `json:"splits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode splits: %v", err)
	}
	if len(body.Splits) != 2 || *body.Splits[0].TotalDistanceM == 400 {
		t.Fatalf("splits %+v", body.Splits)
	}

	// Segment laps are adjusted, but their body carries no value field,
	// so the header names none.
	start := rvtStart.Add(200 * time.Second)
	el, dist := 400.0, 300.0
	if err := e.h.DB.InsertActivitySegmentLaps(e.ctx, id, []model.SegmentLapRecord{{
		ID: uuid.NewString(), StartTime: &start, TotalElapsedTimeS: &el, TotalDistanceM: &dist,
	}}); err != nil {
		t.Fatalf("insert segment lap: %v", err)
	}
	if _, fields, err := e.h.DB.GetEffectiveSegmentLaps(e.ctx, id, 50, 0); err != nil || len(fields) == 0 {
		t.Fatalf("segment laps not adjusted: %v %v", fields, err)
	}
	rec = e.detailsReq(e.userID, id, "segment-laps")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Derived-Fields") != "" {
		t.Fatalf("segment laps: %d %q", rec.Code, rec.Header().Get("X-Derived-Fields"))
	}

	// A foreign activity stays 404.
	other := insertTestUser(t, e.pool)
	for _, route := range []string{"laps", "splits", "segment-laps"} {
		if rec := e.detailsReq(other, id, route); rec.Code != http.StatusNotFound {
			t.Fatalf("foreign %s: %d, want 404", route, rec.Code)
		}
	}
}

func TestDetailsAPI_FileActivityIsStored(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id := e.lapsActivity(rvtRound(total))

	rec := e.detailsReq(e.userID, id, "laps")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Derived-Fields") != "" {
		t.Fatalf("laps: %d %q", rec.Code, rec.Header().Get("X-Derived-Fields"))
	}
	raw, err := e.h.DB.GetLaps(e.ctx, id)
	if err != nil {
		t.Fatalf("raw laps: %v", err)
	}
	want, _ := json.Marshal(raw)
	if got := bytes.TrimSpace(rec.Body.Bytes()); !bytes.Equal(got, want) {
		t.Fatalf("laps body differs from the stored rows:\n got %s\nwant %s", got, want)
	}
	rec = e.detailsReq(e.userID, id, "splits")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Derived-Fields") != "" {
		t.Fatalf("splits: %d %q", rec.Code, rec.Header().Get("X-Derived-Fields"))
	}
}
