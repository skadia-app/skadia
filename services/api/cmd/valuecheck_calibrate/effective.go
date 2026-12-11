package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Consistency tolerances of the -effective report: the distance tolerance
// is the layer's stale test (max(1 m, 0.1 %)); speeds agree to the
// centimetre per second or 0.1 %.
const (
	effDistTolM      = 1.0
	effSpeedTolMS    = 0.01
	effRelativeTol   = 0.001
	effStatusOK      = "ok"
	effStatusDiff    = "mismatch"
	effStatusNoValue = "no_value"

	// Lap consistency: device laps that tile the window sum to the derived
	// total up to float64 rounding, so they agree with the planned applied
	// value within lapRelTol (relative).
	lapRelTol          = 1e-6
	lapStatusOK        = "ok"
	lapStatusDiff      = "mismatch"
	lapStatusUntiled   = "untiled"
	lapStatusUnchanged = "unadjusted"
)

// effectiveLine is the -effective outcome of one activity: the plan's
// distance and maximum speed next to what the effective stream layer
// derives for that plan.
type effectiveLine struct {
	ID       string            `json:"id"`
	Distance valuecheck.Source `json:"distance_source"`
	DEM      bool              `json:"elevation_dem"`
	// PlannedM is the planned applied distance, PlannedMaxMS the planned
	// maximum speed (nil = not planned).
	PlannedM     *float64 `json:"planned_m,omitempty"`
	PlannedMaxMS *float64 `json:"planned_max_ms,omitempty"`
	// DerivedM is the last derived cumulative distance, DerivedMaxMS the
	// maximum derived point speed (nil = nothing derived).
	DerivedM      *float64 `json:"derived_m,omitempty"`
	DerivedMaxMS  *float64 `json:"derived_max_ms,omitempty"`
	Rows          int      `json:"rows"`
	OutsideWindow int      `json:"outside_window"`
	Stale         bool     `json:"stale"`
	LoadMS        float64  `json:"load_ms"`
	DeriveMS      float64  `json:"derive_ms"`
	// Laps is the device-lap consistency (nil = no distance derived or no
	// laps).
	Laps *lapLine `json:"laps,omitempty"`
}

// lapLine is the device-lap part of an -effective line: the sum of the lap
// distances after adjustment next to the planned applied value.
type lapLine struct {
	Laps         int `json:"laps"`
	WithoutStart int `json:"without_start"`
	Ranged       int `json:"ranged"`
	// SumM is the adjusted lap distance sum (nil = nothing adjusted).
	SumM *float64 `json:"sum_m,omitempty"`
	// Uncovered counts the window rows the laps do not tile.
	Uncovered int `json:"uncovered_rows"`
}

// planEffective reports whether the plan yields per-point values the
// effective layer derives: a non-file distance that applies, or
// elevation-model altitude.
func planEffective(p database.ValueTotalsPlan) (dist valuecheck.Source, dem, ok bool) {
	dist = valuecheck.SourceFile
	if mp, found := p.Metrics[valuecheck.MetricDistance]; found && !mp.Fallback &&
		(mp.Effective == valuecheck.SourceGPS || mp.Effective == valuecheck.SourceGroup) {
		dist = mp.Effective
	}
	if mp, found := p.Metrics[valuecheck.MetricElevation]; found && mp.Effective == valuecheck.SourceDEM {
		dem = true
	}
	return dist, dem, dist != valuecheck.SourceFile || dem
}

// probeEffective derives the effective stream of one planned activity
// inside the plan's READ ONLY transaction.
func probeEffective(ctx context.Context, tx pgx.Tx, id string, p database.ValueTotalsPlan) (*effectiveLine, error) {
	dist, dem, ok := planEffective(p)
	if !ok {
		return nil, nil
	}
	line := &effectiveLine{ID: id, Distance: dist, DEM: dem}
	if dist != valuecheck.SourceFile {
		mp := p.Metrics[valuecheck.MetricDistance]
		line.PlannedM = mp.EffectiveValue
		if mp.EffectiveValue != nil && p.Result != nil && p.Result.Speeds != nil {
			line.PlannedMaxMS = p.Result.Speeds.MaxSpeedMS(dist, *mp.EffectiveValue)
		}
	}
	pr, err := database.ProbeEffectiveStream(ctx, tx, id, dist, line.PlannedM, dem)
	if err != nil {
		return nil, err
	}
	line.DerivedM, line.DerivedMaxMS = pr.LastCumulativeM, pr.MaxSpeedMS
	line.Rows, line.OutsideWindow, line.Stale = pr.Rows, pr.OutsideWindow, pr.Stale
	line.LoadMS = float64(pr.Load.Microseconds()) / 1000
	line.DeriveMS = float64(pr.Derive.Microseconds()) / 1000
	if dist != valuecheck.SourceFile {
		lp, err := database.ProbeEffectiveLaps(ctx, tx, id, dist, line.PlannedM, dem)
		if err != nil {
			return nil, err
		}
		if lp.Laps > 0 {
			line.Laps = &lapLine{Laps: lp.Laps, WithoutStart: lp.WithoutStart, Ranged: lp.Ranged, SumM: lp.SumM, Uncovered: lp.Uncovered}
		}
	}
	return line, nil
}

func withinTol(a, b *float64, abs float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return math.Abs(*a-*b) <= max(abs, effRelativeTol*math.Abs(*a))
}

// status classifies one line: ok when the derived distance and maximum
// speed agree with the plan (a dem-only line has nothing to compare),
// no_value when the plan has no applied distance, mismatch otherwise.
func (l *effectiveLine) status() string {
	if l.Distance == valuecheck.SourceFile {
		return effStatusOK
	}
	if l.PlannedM == nil {
		return effStatusNoValue
	}
	if !withinTol(l.PlannedM, l.DerivedM, effDistTolM) || !withinTol(l.PlannedMaxMS, l.DerivedMaxMS, effSpeedTolMS) {
		return effStatusDiff
	}
	return effStatusOK
}

// lapStatus classifies the lap part of a line with laps: unadjusted when
// no lap distance was adjusted, untiled when the laps leave window rows out
// or some lap has no range (the sum then differs by design), mismatch when
// tiling laps miss the planned value by more than lapRelTol, ok otherwise.
func (l *effectiveLine) lapStatus() string {
	lp := l.Laps
	switch {
	case lp.SumM == nil || l.PlannedM == nil:
		return lapStatusUnchanged
	case lp.Uncovered > 0 || lp.Ranged < lp.Laps:
		return lapStatusUntiled
	case math.Abs(*lp.SumM-*l.PlannedM) > lapRelTol*math.Abs(*l.PlannedM):
		return lapStatusDiff
	}
	return lapStatusOK
}

func fmtOpt(v *float64, prec int) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.*f", prec, *v)
}

func fmtDelta(a, b *float64, prec int) string {
	if a == nil || b == nil {
		return "-"
	}
	return fmt.Sprintf("%+.*f", prec, *b-*a)
}

// writeEffectiveReport writes the per-activity consistency table (sorted
// by id) and the totals.
func writeEffectiveReport(w io.Writer, lines []*effectiveLine) {
	sorted := slices.Clone(lines)
	slices.SortFunc(sorted, func(a, b *effectiveLine) int { return strings.Compare(a.ID, b.ID) })

	fmt.Fprintf(w, "\n== effective stream consistency (%d activities) ==\n", len(sorted))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "id\tdist\tdem\tplanned_m\tderived_m\tdelta_m\tplanned_max\tderived_max\tdelta_max\trows\toutside\tload_ms\tderive_ms\tus_per_row\tstale\tstatus\t")
	counts := map[string]int{}
	var rows int
	var deriveMS, maxUS float64
	for _, l := range sorted {
		st := l.status()
		counts[st]++
		usRow := "-"
		if l.Rows > 0 {
			u := l.DeriveMS * 1000 / float64(l.Rows)
			usRow = fmt.Sprintf("%.2f", u)
			rows += l.Rows
			deriveMS += l.DeriveMS
			maxUS = max(maxUS, u)
		}
		fmt.Fprintf(tw, "%s\t%s\t%t\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%.1f\t%.1f\t%s\t%t\t%s\t\n",
			l.ID, l.Distance, l.DEM,
			fmtOpt(l.PlannedM, 1), fmtOpt(l.DerivedM, 1), fmtDelta(l.PlannedM, l.DerivedM, 1),
			fmtOpt(l.PlannedMaxMS, 3), fmtOpt(l.DerivedMaxMS, 3), fmtDelta(l.PlannedMaxMS, l.DerivedMaxMS, 3),
			l.Rows, l.OutsideWindow, l.LoadMS, l.DeriveMS, usRow, l.Stale, st)
	}
	tw.Flush() //nolint:errcheck // report output
	fmt.Fprintf(w, "status: ok=%d mismatch=%d no_value=%d\n", counts[effStatusOK], counts[effStatusDiff], counts[effStatusNoValue])
	if rows > 0 {
		fmt.Fprintf(w, "derivation: %d rows, %.1f ms total, %.2f us/row mean, %.2f us/row max\n",
			rows, deriveMS, deriveMS*1000/float64(rows), maxUS)
	}
	writeLapReport(w, sorted)
}

// writeLapReport writes the device-lap consistency of the lines with laps
// (lines sorted by id): the adjusted lap sum against the planned applied
// value and the derived total, relative to the planned value.
func writeLapReport(w io.Writer, sorted []*effectiveLine) {
	var withLaps []*effectiveLine
	for _, l := range sorted {
		if l.Laps != nil {
			withLaps = append(withLaps, l)
		}
	}
	fmt.Fprintf(w, "\n== device lap consistency (%d activities with laps) ==\n", len(withLaps))
	if len(withLaps) == 0 {
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "id\tdist\tlaps\tno_start\tranged\tuncovered\tplanned_m\tlap_sum_m\tdelta_m\trel_delta\tderived_m\tdelta_derived_m\tstatus\t")
	counts := map[string]int{}
	noStart := 0
	for _, l := range withLaps {
		st := l.lapStatus()
		counts[st]++
		lp := l.Laps
		noStart += lp.WithoutStart
		rel := "-"
		if lp.SumM != nil && l.PlannedM != nil && *l.PlannedM != 0 {
			rel = fmt.Sprintf("%.1e", (*lp.SumM-*l.PlannedM) / *l.PlannedM)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n",
			l.ID, l.Distance, lp.Laps, lp.WithoutStart, lp.Ranged, lp.Uncovered,
			fmtOpt(l.PlannedM, 3), fmtOpt(lp.SumM, 3), fmtDelta(l.PlannedM, lp.SumM, 3), rel,
			fmtOpt(l.DerivedM, 3), fmtDelta(l.DerivedM, lp.SumM, 3), st)
	}
	tw.Flush() //nolint:errcheck // report output
	fmt.Fprintf(w, "lap status: ok=%d mismatch=%d untiled=%d unadjusted=%d; laps without start_time: %d\n",
		counts[lapStatusOK], counts[lapStatusDiff], counts[lapStatusUntiled], counts[lapStatusUnchanged], noStart)
}
