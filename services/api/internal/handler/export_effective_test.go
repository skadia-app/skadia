package handler

import (
	"bytes"
	"context"
	"encoding/xml"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Generated exports serialise the effective stream and totals, on the
// synthetic hike of recompute_value_totals_test.go with a distance channel
// that counts half the walked path.

func (e *rvtEnv) exportReq(id, format string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}/export", e.h.ExportActivity)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/export?format="+format, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("export %s: %d %s", format, rec.Code, rec.Body.String())
	}
	return rec
}

type exportFITRecord struct{ dist, speed float64 }

func decodeExportFIT(t *testing.T, b []byte) (recs []exportFITRecord, sessions []*mesgdef.Session) {
	t.Helper()
	fit, err := decoder.New(bytes.NewReader(b), decoder.WithIgnoreChecksum()).Decode()
	if err != nil {
		t.Fatalf("decode exported FIT: %v", err)
	}
	for i := range fit.Messages {
		switch fit.Messages[i].Num {
		case typedef.MesgNumRecord:
			r := mesgdef.NewRecord(&fit.Messages[i])
			recs = append(recs, exportFITRecord{dist: r.DistanceScaled(), speed: r.EnhancedSpeedScaled()})
		case typedef.MesgNumSession:
			sessions = append(sessions, mesgdef.NewSession(&fit.Messages[i]))
		}
	}
	return recs, sessions
}

func TestGeneratedExportsAreEffective(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFITScaled(t, rvtRound(total*0.5), 0.5))
	c := e.cols(id)
	if c.DistanceM == nil || rvtStr(c.DistanceSource) == "" {
		t.Fatal("activity without effective distance")
	}
	want := *c.DistanceM
	eff, meta, err := e.h.DB.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil || !meta.Sources.Derives() {
		t.Fatalf("effective points: meta %+v, err %v", meta, err)
	}

	t.Run("tcx", func(t *testing.T) {
		var db tcxDatabase
		if err := xml.Unmarshal(e.exportReq(id, "tcx").Body.Bytes(), &db); err != nil {
			t.Fatalf("decode TCX: %v", err)
		}
		lap := db.Activities.Activity.Lap
		pts := lap.Track.Points
		if len(pts) != len(eff) {
			t.Fatalf("TCX points %d, effective points %d", len(pts), len(eff))
		}
		last := pts[len(pts)-1].DistanceMeters
		if last == nil || math.Abs(*last-want) > 0.01 {
			t.Fatalf("TCX last distance %v, activities.distance_m %v", last, want)
		}
		if math.Abs(lap.DistanceMeters-want) > 0.01 {
			t.Fatalf("TCX lap distance %v, want %v", lap.DistanceMeters, want)
		}
	})

	t.Run("fit", func(t *testing.T) {
		recs, sessions := decodeExportFIT(t, e.exportReq(id, "fit").Body.Bytes())
		if len(recs) != len(eff) || len(sessions) != 1 {
			t.Fatalf("FIT records %d (want %d), sessions %d", len(recs), len(eff), len(sessions))
		}
		if math.Abs(recs[len(recs)-1].dist-want) > 0.02 {
			t.Fatalf("FIT last record distance %v, want %v", recs[len(recs)-1].dist, want)
		}
		if got := float64(sessions[0].TotalDistance) / 100; math.Abs(got-want) > 0.02 {
			t.Fatalf("FIT session distance %v, want %v", got, want)
		}
		for i, r := range recs {
			if eff[i].SpeedMS != nil && math.Abs(r.speed-*eff[i].SpeedMS) > 0.002 {
				t.Fatalf("record %d speed %v, effective %v", i, r.speed, *eff[i].SpeedMS)
			}
		}
	})

	t.Run("gpx", func(t *testing.T) {
		var g gpxRoot
		if err := xml.Unmarshal(e.exportReq(id, "gpx").Body.Bytes(), &g); err != nil {
			t.Fatalf("decode GPX: %v", err)
		}
		n := len(g.Trk.Seg.Points)
		withPos := 0
		for _, p := range eff {
			if p.Lat != nil && p.Lng != nil {
				withPos++
			}
		}
		if n != withPos {
			t.Fatalf("GPX trackpoints %d, effective points with a position %d", n, withPos)
		}
	})

	t.Run("zip entry equals single export", func(t *testing.T) {
		act, err := e.h.DB.GetActivity(e.ctx, id)
		if err != nil || act == nil {
			t.Fatalf("load activity: %v", err)
		}
		for _, f := range []string{"gpx", "tcx", "fit"} {
			data, _, err := e.h.exportActivityBytes(e.ctx, act, f)
			if err != nil {
				t.Fatalf("exportActivityBytes %s: %v", f, err)
			}
			if !bytes.Equal(data, e.exportReq(id, f).Body.Bytes()) {
				t.Fatalf("%s: ZIP bytes differ from the single export", f)
			}
		}
	})

	t.Run("multisport child", func(t *testing.T) {
		parent := uuid.NewString()
		e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'multisport', $3)`, parent, e.userID, rvtStart)
		e.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, id)
		recs, sessions := decodeExportFIT(t, e.exportReq(parent, "fit").Body.Bytes())
		if len(recs) != len(eff) || len(sessions) != 1 {
			t.Fatalf("multisport FIT records %d (want %d), sessions %d", len(recs), len(eff), len(sessions))
		}
		if math.Abs(recs[len(recs)-1].dist-want) > 0.02 {
			t.Fatalf("multisport last record distance %v, want %v", recs[len(recs)-1].dist, want)
		}
	})
}

func TestGeneratedExportsOfFileActivityAreStored(t *testing.T) {
	e := newRVTEnv(t)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	act, err := e.h.DB.GetActivity(e.ctx, id)
	if err != nil || act == nil {
		t.Fatalf("load activity: %v", err)
	}
	raw, err := e.h.DB.GetActivityStreams(e.ctx, id)
	if err != nil {
		t.Fatalf("raw streams: %v", err)
	}
	for format, write := range map[string]func(*bytes.Buffer){
		"gpx": func(b *bytes.Buffer) { writeGPXBytes(b, act, raw) },
		"tcx": func(b *bytes.Buffer) { writeTCXBytes(b, act, raw) },
		"fit": func(b *bytes.Buffer) { writeFITBytes(b, act, raw) },
	} {
		var want bytes.Buffer
		write(&want)
		if !bytes.Equal(want.Bytes(), e.exportReq(id, format).Body.Bytes()) {
			t.Fatalf("%s export of a file activity differs from the raw-stream golden", format)
		}
	}
}
