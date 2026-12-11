package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// demCoverageLine is the -dem-coverage outcome of one activity: the result
// of database.DEMCoverage and how long the call took.
type demCoverageLine struct {
	Status string  `json:"status"`
	Pct    float64 `json:"pct"`
	Tested int     `json:"tested"`
	Points int     `json:"points"`
	MS     float64 `json:"ms"`
}

// probeDEMCoverage runs database.DEMCoverage for one activity inside its
// own READ ONLY transaction, so the timing covers the coverage check alone.
func probeDEMCoverage(ctx context.Context, pool *pgxpool.Pool, db *database.DB, id string, s valueSchema) (*demCoverageLine, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only transaction

	start := time.Now()
	c, err := db.DEMCoverage(ctx, newSchemaTx(tx, s), id)
	if err != nil {
		return nil, err
	}
	return &demCoverageLine{
		Status: c.Status, Pct: c.Pct, Tested: c.Tested, Points: c.Points,
		MS: float64(time.Since(start).Microseconds()) / 1000,
	}, nil
}

// formatDEMCoverage renders the coverage of one activity for the detail
// output.
func formatDEMCoverage(l *demCoverageLine) string {
	return fmt.Sprintf("  dem coverage: %s %.1f%% (tested %d of %d gps rows, %.1f ms)\n",
		l.Status, l.Pct, l.Tested, l.Points, l.MS)
}

// demCoverageStatuses is the report order of the coverage states.
var demCoverageStatuses = []string{
	database.DEMCoverageComplete, database.DEMCoveragePartial,
	database.DEMCoverageNone, database.DEMCoverageNoGPS,
}

// demCoverageSizeBands groups the call times by the number of GPS rows;
// each band holds activities with fewer rows than its limit.
var demCoverageSizeBands = []struct {
	label string
	limit int
}{
	{"< 5k", 5_000},
	{"5k-20k", 20_000},
	{"20k-50k", 50_000},
	{">= 50k", math.MaxInt},
}

// demCoveragePartialBands groups partial results by covered share; each
// band holds results below its limit.
var demCoveragePartialBands = []struct {
	label string
	limit float64
}{
	{"< 25%", 25},
	{"25-50%", 50},
	{"50-75%", 75},
	{"75-90%", 90},
	{">= 90%", math.Inf(1)},
}

// demCoverageTally collects the -dem-coverage outcomes.
type demCoverageTally struct {
	lines []*demCoverageLine
}

func (t *demCoverageTally) add(l *demCoverageLine) {
	t.lines = append(t.lines, l)
}

// msStats returns median, 95th percentile (nearest rank) and maximum.
func msStats(ms []float64) (median, p95, maxMS float64) {
	s := slices.Clone(ms)
	slices.Sort(s)
	n := len(s)
	if n == 0 {
		return 0, 0, 0
	}
	if n%2 == 1 {
		median = s[n/2]
	} else {
		median = (s[n/2-1] + s[n/2]) / 2
	}
	rank := int(math.Ceil(0.95*float64(n))) - 1
	return median, s[max(0, rank)], s[n-1]
}

// write renders the coverage distribution, the partial shares and the call
// times by stream size; tiles is the usable tile fingerprint
// (database.DEMTileFingerprint).
func (t *demCoverageTally) write(w io.Writer, tiles string) {
	n := len(t.lines)
	fmt.Fprintf(w, "\n== elevation model coverage (%d activities, usable tiles %s) ==\n", n, tiles)
	counts := map[string]int{}
	partialBand := make([]int, len(demCoveragePartialBands))
	for _, l := range t.lines {
		counts[l.Status]++
		if l.Status != database.DEMCoveragePartial {
			continue
		}
		for i, b := range demCoveragePartialBands {
			if l.Pct < b.limit {
				partialBand[i]++
				break
			}
		}
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "status\tn\t%")
	for _, st := range demCoverageStatuses {
		fmt.Fprintf(tw, "%s\t%d\t%.1f\n", st, counts[st], pct(counts[st], n))
	}
	tw.Flush() //nolint:errcheck // report output

	if counts[database.DEMCoveragePartial] > 0 {
		parts := make([]string, len(demCoveragePartialBands))
		for i, b := range demCoveragePartialBands {
			parts[i] = fmt.Sprintf("%s %d", b.label, partialBand[i])
		}
		fmt.Fprintf(w, "partial by covered share: %s\n", strings.Join(parts, " | "))
	}

	fmt.Fprintln(w, "\ncoverage call time (ms) by gps rows:")
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "gps rows\tn\tmedian\tp95\tmax\t")
	all := make([]float64, 0, n)
	lower := 0
	for _, b := range demCoverageSizeBands {
		var ms []float64
		for _, l := range t.lines {
			if l.Points >= lower && l.Points < b.limit {
				ms = append(ms, l.MS)
			}
		}
		lower = b.limit
		med, p95, mx := msStats(ms)
		fmt.Fprintf(tw, "%s\t%d\t%.1f\t%.1f\t%.1f\t\n", b.label, len(ms), med, p95, mx)
	}
	for _, l := range t.lines {
		all = append(all, l.MS)
	}
	med, p95, mx := msStats(all)
	fmt.Fprintf(tw, "all\t%d\t%.1f\t%.1f\t%.1f\t\n", n, med, p95, mx)
	tw.Flush() //nolint:errcheck // report output

	if n > 0 {
		largest := slices.MaxFunc(t.lines, func(a, b *demCoverageLine) int { return a.Points - b.Points })
		fmt.Fprintf(w, "largest stream: %d gps rows, %d tested, %s, %.1f ms\n",
			largest.Points, largest.Tested, largest.Status, largest.MS)
	}
}
