package handler

import (
	"bytes"
	"context"
	"encoding/xml"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Generated exports serialise the effective stream and totals, on the
// synthetic hike of recompute_value_totals_test.go with a distance channel
// that counts half the walked path.

func (e *rvtEnv) exportReq(id, format string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Use(httpcache.DefaultNoStore)
	r.Get("/api/v1/activities/{id}/export", e.h.ExportActivity)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/export?format="+format, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("export %s: %d %s", format, rec.Code, rec.Body.String())
	}
	assertCachePolicy(e.t, rec.Header(), httpcache.NoStore)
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
		var startedAt, endedAt time.Time
		if err := e.pool.QueryRow(e.ctx, `SELECT started_at, ended_at FROM activities WHERE id = $1`, id).Scan(&startedAt, &endedAt); err != nil {
			t.Fatalf("load window: %v", err)
		}
		// Stored rows outside [started_at, ended_at] must not reach the file.
		lat, lng := 1.0, 2.0
		stray := []time.Time{startedAt.Add(-30 * time.Second), endedAt.Add(30 * time.Second), endedAt.Add(31 * time.Second)}
		for _, at := range stray {
			insertRawStreamRow(t, e.ctx, e.pool, id, at, &lat, &lng, nil, nil)
		}
		t.Cleanup(func() {
			e.exec(`DELETE FROM activity_streams WHERE activity_id = $1 AND (time < $2 OR time > $3)`, id, startedAt, endedAt)
		})
		var g gpxRoot
		if err := xml.Unmarshal(e.exportReq(id, "gpx").Body.Bytes(), &g); err != nil {
			t.Fatalf("decode GPX: %v", err)
		}
		var want []string
		for _, p := range eff {
			if p.Lat != nil && p.Lng != nil {
				want = append(want, p.Time.Format(time.RFC3339))
			}
		}
		got := make([]string, 0, len(g.Trk.Seg.Points))
		for _, p := range g.Trk.Seg.Points {
			got = append(got, p.Time)
			ts, err := time.Parse(time.RFC3339, p.Time)
			if err != nil || ts.Before(startedAt) || ts.After(endedAt) {
				t.Fatalf("trackpoint %q outside the window [%s, %s] (err %v)", p.Time, startedAt, endedAt, err)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("GPX trackpoint times differ from the effective points: %d vs %d", len(got), len(want))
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

// strictDecodeExportFIT decodes with header and file CRC verification (the
// import parser skips the checksum) and returns the records' timestamps and
// distances in file order.
func strictDecodeExportFIT(t *testing.T, b []byte) (ts []int64, dist []float64, sessionDist []float64) {
	t.Helper()
	dec := decoder.New(bytes.NewReader(b))
	if !dec.Next() {
		t.Fatal("no FIT sequence in export")
	}
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("strict decode (header/file CRC): %v", err)
	}
	if dec.Next() {
		t.Fatal("trailing data after the FIT sequence")
	}
	for i := range fit.Messages {
		switch fit.Messages[i].Num {
		case typedef.MesgNumRecord:
			r := mesgdef.NewRecord(&fit.Messages[i])
			ts = append(ts, r.Timestamp.Unix())
			dist = append(dist, r.DistanceScaled())
		case typedef.MesgNumSession:
			sessionDist = append(sessionDist, float64(mesgdef.NewSession(&fit.Messages[i]).TotalDistance)/100)
		}
	}
	return ts, dist, sessionDist
}

func assertFITRoundTrip(t *testing.T, b []byte, wantRecords int, wantDist float64) {
	t.Helper()
	ts, dist, sess := strictDecodeExportFIT(t, b)
	if len(ts) != wantRecords {
		t.Fatalf("records %d, want %d", len(ts), wantRecords)
	}
	for i := 1; i < len(ts); i++ {
		if ts[i] <= ts[i-1] || dist[i] < dist[i-1] {
			t.Fatalf("record %d: time %d/%d, distance %v/%v not increasing", i, ts[i-1], ts[i], dist[i-1], dist[i])
		}
	}
	if len(sess) != 1 || math.Abs(sess[0]-dist[len(dist)-1]) > 0.02 || math.Abs(sess[0]-wantDist) > 0.02 {
		t.Fatalf("session distance %v, last record %v, activities.distance_m %v", sess, dist[len(dist)-1], wantDist)
	}
}

func TestGeneratedFITRoundTrip(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFITScaled(t, rvtRound(total*0.5), 0.5))
	act, err := e.h.DB.GetActivity(e.ctx, id)
	if err != nil || act == nil || act.DistanceM == nil || act.ElapsedTimeS == nil {
		t.Fatalf("load activity: %v", err)
	}
	eff, _, err := e.h.DB.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatalf("effective points: %v", err)
	}

	single := e.exportReq(id, "fit").Body.Bytes()
	assertFITRoundTrip(t, single, len(eff), *act.DistanceM)

	re, err := fitimport.ParseFIT(bytes.NewReader(single), "export.fit")
	if err != nil {
		t.Fatalf("re-import: %v", err)
	}
	if math.Abs(re.DistanceM-*act.DistanceM) > 0.02 || re.ElapsedTimeS != *act.ElapsedTimeS {
		t.Fatalf("re-import distance %v / elapsed %d, want %v / %d", re.DistanceM, re.ElapsedTimeS, *act.DistanceM, *act.ElapsedTimeS)
	}

	parent := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'multisport', $3)`, parent, e.userID, rvtStart)
	e.exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, id)
	multi := e.exportReq(parent, "fit").Body.Bytes()
	parentRow, err := e.h.DB.GetActivity(e.ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	bulk, _, err := e.h.exportActivityBytes(e.ctx, parentRow, "fit")
	if err != nil || !bytes.Equal(bulk, multi) {
		t.Fatalf("archived multisport differs from individual export: %v", err)
	}
	assertFITRoundTrip(t, multi, len(eff), *act.DistanceM)
	parsed, err := fitimport.ParseMultiSessionFIT(multi, "export.fit")
	if err != nil || len(parsed) == 0 {
		t.Fatalf("multisport re-import: %v", err)
	}
	if math.Abs(parsed[0].DistanceM-*act.DistanceM) > 0.02 || parsed[0].ElapsedTimeS != *act.ElapsedTimeS {
		t.Fatalf("multisport re-import distance %v / elapsed %d, want %v / %d", parsed[0].DistanceM, parsed[0].ElapsedTimeS, *act.DistanceM, *act.ElapsedTimeS)
	}
}
