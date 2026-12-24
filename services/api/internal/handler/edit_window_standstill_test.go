package handler

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// buildStandstillGPX returns 10 minutes of riding, one point per second,
// followed by 10 minutes without movement.
func buildStandstillGPX() []byte {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>cycling</type><trkseg>`)
	for s := range 1201 {
		fmt.Fprintf(&sb, `<trkpt lat="%.8f" lon="-30.5"><ele>10</ele><time>%s</time></trkpt>`,
			-40+float64(min(s, 600))*3/111_320, editWindowBase.Add(time.Duration(s)*time.Second).Format(time.RFC3339))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return []byte(sb.String())
}

// distance returns the distance and average speed of an activity as stored.
func (f sportFlowFixture) distance(t *testing.T, id string) (distance, avgSpeed *float64) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `SELECT distance_m, avg_speed_ms FROM activities WHERE id = $1`, id).
		Scan(&distance, &avgSpeed); err != nil {
		t.Fatalf("read distance: %v", err)
	}
	return distance, avgSpeed
}

// A window without movement covers 0 m. The distance of the whole recording
// must not stay, neither after the edit nor after a recalculation or reprocess.
func TestStandstillWindowCoversNoDistance(t *testing.T) {
	stop, end := editWindowBase.Add(11*time.Minute), editWindowBase.Add(20*time.Minute)
	for _, op := range []string{"trim", "split"} {
		t.Run(op, func(t *testing.T) {
			f := newEditWindowFixture(t)
			id := f.importedFile(t, "gpx", buildStandstillGPX())
			if whole, _ := f.distance(t, id); whole == nil || *whole < 1700 {
				t.Fatalf("test setup: distance of the recording %v, want about 1800", whole)
			}
			if op == "trim" {
				f.postEdit(t, op, id, map[string]string{"trim_start": stop.Format(time.RFC3339), "trim_end": end.Format(time.RFC3339)})
			} else {
				var resp struct {
					NewID string `json:"new_activity_id"`
				}
				if err := json.Unmarshal(f.postEdit(t, op, id, map[string]string{"split_at": stop.Format(time.RFC3339)}), &resp); err != nil {
					t.Fatal(err)
				}
				id = resp.NewID
			}
			check := func(step string) {
				t.Helper()
				distance, avg := f.distance(t, id)
				if distance == nil || *distance != 0 || avg == nil || *avg != 0 {
					t.Errorf("after the %s: distance %v, average speed %v, want 0 and 0", step, distance, avg)
				}
			}
			check(op)
			if err := f.h.recalcActivityMetricsFromStreams(t.Context(), id, f.userID); err != nil {
				t.Fatal(err)
			}
			check("recalculation")
			if op == "trim" {
				f.reprocess(t, id, "metrics")
				check("reprocess")
			}
		})
	}
}

// A part whose points count no distance has an unknown distance, not 0 m.
func TestSplitPartWithoutDistancePoints(t *testing.T) {
	e := newWTEnv(t)
	pts := wtPoints()
	for i := wtDurS / 2; i < len(pts); i++ {
		pts[i].DistanceM, pts[i].SpeedMS, pts[i].Lat, pts[i].Lng = nil, nil, nil, nil
	}
	part2 := e.splitPart2(e.activityWith(pts))
	var distance, avg *float64
	if err := e.pool.QueryRow(e.ctx, `SELECT distance_m, avg_speed_ms FROM activities WHERE id = $1`, part2).Scan(&distance, &avg); err != nil {
		t.Fatal(err)
	}
	if distance != nil || avg != nil {
		t.Errorf("distance %v, average speed %v, want both unknown", distance, avg)
	}
}

// The second part of a split has no file. Its moving time still follows a sport
// chosen later, from the points of the part.
func TestSplitPartMovingTimeFollowsTheSport(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedFile(t, "gpx", buildStandstillGPX())
	var resp struct {
		NewID string `json:"new_activity_id"`
	}
	at := editWindowBase.Add(5 * time.Minute)
	if err := json.Unmarshal(f.postEdit(t, "split", id, map[string]string{"split_at": at.Format(time.RFC3339)}), &resp); err != nil {
		t.Fatal(err)
	}
	moving := func() (s int) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `SELECT moving_time_s FROM activities WHERE id = $1`, resp.NewID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := moving(); got < 290 || got > 310 {
		t.Fatalf("test setup: moving time %d s, want about 300", got)
	}
	// Every second counts for this sport.
	if _, err := f.pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'strength_training', sub_type = NULL, sport_type_is_manual = true
		WHERE id = $1`, resp.NewID); err != nil {
		t.Fatal(err)
	}
	f.reprocess(t, resp.NewID, "metrics")
	if got := moving(); got != 900 {
		t.Errorf("moving time %d s after the change of the sport, want the 900 s of the part", got)
	}
}
