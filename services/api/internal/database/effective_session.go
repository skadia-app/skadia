package database

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// sessionGradeMaxGap is the longest gap between consecutive points that
// still counts as one interval for the session grade statistics.
const sessionGradeMaxGap = 60 * time.Second

// SessionGradeStats are the session grade statistics recomputed from the
// effective per-point grade. A nil field has no value (no counted interval
// or no point of that sign).
type SessionGradeStats struct {
	AvgGradePct    *float64
	AvgPosGradePct *float64
	AvgNegGradePct *float64
	MaxPosGradePct *float64
	MaxNegGradePct *float64
}

// ApplyTo overlays the statistics on the grade fields of a. A field
// without a value keeps the stored device value. The stored columns are
// not touched; a is a read copy.
func (s *SessionGradeStats) ApplyTo(a *model.Activity) {
	if s == nil || a == nil {
		return
	}
	for _, f := range []struct{ dst, src **float64 }{
		{&a.AvgGradePct, &s.AvgGradePct},
		{&a.AvgPosGradePct, &s.AvgPosGradePct},
		{&a.AvgNegGradePct, &s.AvgNegGradePct},
		{&a.MaxPosGradePct, &s.MaxPosGradePct},
		{&a.MaxNegGradePct, &s.MaxNegGradePct},
	} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}
}

// EffectiveSessionGradeStats recomputes the session grade statistics from
// the effective grade of the activity. It returns nil when the grade is not
// derived (the stored statistics apply). The vertical-speed and VAM
// statistics stay device values.
//
// Intervals are consecutive points with 0 < dt <= 60 s whose both grades
// exist and that do not overlap a timer pause; an interval's grade is the
// mean of its two point grades, weighted by dt. The positive and negative
// averages use the intervals with a grade above and below zero. The
// maxima are the largest positive and smallest negative point grade.
// Values are rounded to two decimals like the device columns. src comes
// from LoadEffectiveStreamSources.
func (db *DB) EffectiveSessionGradeStats(ctx context.Context, src model.EffectiveStreamSources) (*SessionGradeStats, error) {
	if !src.DerivesGrade() {
		return nil, nil
	}
	pts, _, err := db.GetEffectiveStreamPointsPMC(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("session grade statistics: %w", err)
	}
	var windowEnd time.Time
	if src.EndedAt != nil {
		windowEnd = *src.EndedAt
	}
	var paused []valuecheck.TimeRange
	if len(pts) > 1 {
		if paused, err = loadValueCheckPauses(ctx, db.Pool, src.ActivityID, windowEnd); err != nil {
			return nil, fmt.Errorf("session grade statistics: %w", err)
		}
	}
	return sessionGradeStats(pts, paused), nil
}

// sessionGradeStats is the pure part of EffectiveSessionGradeStats.
func sessionGradeStats(pts []model.StreamPoint, paused []valuecheck.TimeRange) *SessionGradeStats {
	var allSum, allT, posSum, posT, negSum, negT float64
	var maxPos, maxNeg *float64
	for i, p := range pts {
		if p.GradePct == nil {
			continue
		}
		g := *p.GradePct
		if g > 0 && (maxPos == nil || g > *maxPos) {
			maxPos = &g
		}
		if g < 0 && (maxNeg == nil || g < *maxNeg) {
			maxNeg = &g
		}
		if i == 0 || pts[i-1].GradePct == nil {
			continue
		}
		prev := pts[i-1]
		dt := p.Time.Sub(prev.Time)
		if dt <= 0 || dt > sessionGradeMaxGap || overlapsPause(paused, prev.Time, p.Time) {
			continue
		}
		w := dt.Seconds()
		ig := (*prev.GradePct + g) / 2
		allSum += ig * w
		allT += w
		switch {
		case ig > 0:
			posSum += ig * w
			posT += w
		case ig < 0:
			negSum += ig * w
			negT += w
		}
	}
	mean := func(sum, t float64) *float64 {
		if t == 0 {
			return nil
		}
		return roundedGrade(sum / t)
	}
	out := &SessionGradeStats{
		AvgGradePct:    mean(allSum, allT),
		AvgPosGradePct: mean(posSum, posT),
		AvgNegGradePct: mean(negSum, negT),
	}
	if maxPos != nil {
		out.MaxPosGradePct = roundedGrade(*maxPos)
	}
	if maxNeg != nil {
		out.MaxNegGradePct = roundedGrade(*maxNeg)
	}
	return out
}

func roundedGrade(v float64) *float64 {
	r := math.Round(v*100) / 100
	return &r
}

// overlapsPause reports whether the open interval (from, to) shares time
// with a timer pause.
func overlapsPause(paused []valuecheck.TimeRange, from, to time.Time) bool {
	for _, r := range paused {
		if from.Before(r.End) && to.After(r.Start) {
			return true
		}
	}
	return false
}
