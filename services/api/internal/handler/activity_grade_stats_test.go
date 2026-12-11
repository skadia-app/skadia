package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (e *rvtEnv) detailGrades(id string) model.Activity {
	e.t.Helper()
	rec := e.valueReq(e.userID, http.MethodGet, "/api/v1/activities/"+id, "", nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET detail: %d %s", rec.Code, rec.Body.String())
	}
	var a model.Activity
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		e.t.Fatalf("decode detail: %v", err)
	}
	return a
}

// A derived grade replaces the grade statistics of the detail with the
// effective ones; the stored columns stay.
func TestGetActivity_GradeStatsFromEffectiveGrade(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(e.t, rvtRound(total*0.5)))
	e.exec(`UPDATE activities SET avg_grade_pct = 77, max_pos_grade_pct = 88 WHERE id = $1`, id)

	srcs, err := database.LoadEffectiveStreamSources(e.ctx, e.h.DB.Pool, []string{id})
	if err != nil || !srcs[id].DerivesGrade() {
		t.Fatalf("sources %+v, %v: want a derived grade", srcs[id], err)
	}
	want, err := e.h.DB.EffectiveSessionGradeStats(e.ctx, srcs[id])
	if err != nil || want == nil {
		t.Fatalf("stats %+v, %v", want, err)
	}
	got := e.detailGrades(id)
	if !floatPtrEq(got.AvgGradePct, want.AvgGradePct) || !floatPtrEq(got.MaxPosGradePct, want.MaxPosGradePct) {
		t.Errorf("detail avg %v max_pos %v, want %v / %v", got.AvgGradePct, got.MaxPosGradePct, want.AvgGradePct, want.MaxPosGradePct)
	}
	if got.AvgGradePct != nil && *got.AvgGradePct == 77 {
		t.Error("stored grade statistic served")
	}
	var stored *float64
	if err := e.pool.QueryRow(e.ctx, `SELECT avg_grade_pct FROM activities WHERE id = $1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == nil || *stored != 77 {
		t.Errorf("stored column %v, want untouched 77", stored)
	}
}

// A file activity serves the stored statistics.
func TestGetActivity_GradeStatsStoredForFileActivity(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(e.t, rvtRound(total*0.5)))
	e.exec(`UPDATE activities SET avg_grade_pct = 77 WHERE id = $1`, id)
	got := e.detailGrades(id)
	if got.AvgGradePct == nil || *got.AvgGradePct != 77 {
		t.Errorf("detail avg %v, want stored 77", got.AvgGradePct)
	}
}

func floatPtrEq(a, b *float64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
