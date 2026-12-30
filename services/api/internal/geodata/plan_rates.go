package geodata

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// ---------------------------------------------------------------------------
// Start values and rates
// ---------------------------------------------------------------------------

const mb = 1 << 20

// Start values of the plan, measured on the reference instance; replaced by
// this installation's medians as soon as it has its own figures.
const (
	startDEMCellBytes          = 26 * mb // HGT cell kept
	startDEMCellTransientBytes = 35 * mb // source file while it is converted
	startRoutingTileBytes      = 38 * mb
	startCoverageCellBytes     = 2 * mb // all layers of a cell
	startSegmentBytes          = 41 * mb
	// startDBPerSourceByte is the growth of the OSM tables per source byte
	// of a first import (measured 3.5 to 3.7; 4.6 to 4.9 with the
	// enrichment, which startDBEnrichPerSourceByte books).
	startDBPerSourceByte = 4
	// startDBEnrichPerSourceByte is the growth of the OSM tables per source
	// byte of the first enrichment of an area, which rewrites its ways
	// (measured 0.86 and 1.35).
	startDBEnrichPerSourceByte = 1
	// startFilteredPerSourceByte is the size of the filtered copy the
	// import keeps beside a source, per source byte (measured 0.67 and
	// 0.79).
	startFilteredPerSourceByte = 0.8
	// startDBPeakPerSourceByte is the database's peak growth during any
	// import per source byte, counted from its size before the import: the
	// staging import exists beside the tables it replaces. On a first
	// import the peak contains the lasting growth, which the plan books
	// separately and takes off the transient need. Measured 5.9 for a 48 MB
	// source and 12.6 to 12.7 for a 308 MB source, whose peak was 2.76
	// times the region's table size; the larger value stands, so that a
	// mid-sized import is not understated.
	startDBPeakPerSourceByte = 13
)

// Start values of the duration per cell of the grid steps, used while a step
// has no rate measured on this installation and the area's plan has no OSM
// step (whose per-megabyte start value covers the whole area). Rough: no
// complete measurement exists yet.
var startSecondsPerCell = map[StepID]float64{
	StepDEMDownload:     20,  // one elevation cell (about 25 MB) downloaded and converted
	StepBRouterSegments: 30,  // one 5° segment (about 40 MB) downloaded
	StepCoverageBuild:   120, // every layer of one cell built from the OSM tables
	StepRoutingTiles:    120, // one routing tile built from the OSM tables
}

// minCellsForMedian is the number of present cells of a kind from which
// their median size replaces the start value.
const minCellsForMedian = 5

// sourceRefreshAfter is the age after which a remembered remote size is asked
// again.
const sourceRefreshAfter = 7 * 24 * time.Hour

// maxPatchDiffs is the largest gap a patch closes with daily diffs; a source
// further behind is downloaded again.
const maxPatchDiffs = 90

// rates are this installation's medians.
type rates struct {
	secPerMB map[StepID]float64 // osm_import, osm_enrich
	// secPerMBFetch is the source_fetch rate per fetch kind (FetchDownload,
	// FetchPatch): a download and a patch of the same file take very
	// different times.
	secPerMBFetch map[string]float64
	secPerCell    map[StepID]float64 // the four cell steps
	bytesPerCell  map[CellKind]float64
	dbPerByte     float64 // first-import database growth per source byte
	// dbPerByteMaxSource is the largest source of the imports dbPerByte
	// was measured on.
	dbPerByteMaxSource int64
	dbPeakPerByte      float64
	// dbEnrichPerByte is the database growth of a first enrichment per
	// source byte.
	dbEnrichPerByte float64
	// filteredPerByte is the size of the import's filtered copy per source
	// byte.
	filteredPerByte float64
}

func median(v []float64) (float64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2], true
	}
	return (s[n/2-1] + s[n/2]) / 2, true
}

var cellStepKind = map[StepID]CellKind{
	StepDEMDownload: KindDEMCell, StepBRouterSegments: KindBRouterSegment,
	StepCoverageBuild: KindCoverageTile, StepRoutingTiles: KindRoutingTile,
}

func loadRates(ctx context.Context, q Querier, areas []Area) (rates, error) {
	r := rates{secPerMB: map[StepID]float64{}, secPerMBFetch: map[string]float64{}, secPerCell: map[StepID]float64{},
		bytesPerCell: map[CellKind]float64{}}
	perMB := map[StepID][]float64{}
	perMBFetch := map[string][]float64{}
	perCell := map[StepID][]float64{}
	var dbF, peakF, filteredF, enrichF []float64
	for _, a := range areas {
		for key, st := range a.LastRunStats {
			step := StepID(key)
			if _, ok := cellStepKind[step]; ok {
				if st.Cells > 0 {
					perCell[step] = append(perCell[step], st.Seconds/float64(st.Cells))
				}
				continue
			}
			if st.SourceBytes <= 0 {
				continue
			}
			if step == StepSourceFetch {
				// Only runs that fetched every source the same way.
				if st.Fetch == FetchDownload || st.Fetch == FetchPatch {
					perMBFetch[st.Fetch] = append(perMBFetch[st.Fetch], st.Seconds/(float64(st.SourceBytes)/mb))
				}
				continue
			}
			perMB[step] = append(perMB[step], st.Seconds/(float64(st.SourceBytes)/mb))
			if step == StepOSMEnrich && st.DBBytes > 0 {
				enrichF = append(enrichF, float64(st.DBBytes)/float64(st.SourceBytes))
			}
			if step == StepOSMImport {
				if st.DBBytes > 0 {
					dbF = append(dbF, float64(st.DBBytes)/float64(st.SourceBytes))
					r.dbPerByteMaxSource = max(r.dbPerByteMaxSource, st.SourceBytes)
				}
				if st.DBPeakBytes > 0 {
					peakF = append(peakF, float64(st.DBPeakBytes)/float64(st.SourceBytes))
				}
				if st.FilteredBytes > 0 {
					filteredF = append(filteredF, float64(st.FilteredBytes)/float64(st.SourceBytes))
				}
			}
		}
	}
	for step, v := range perMB {
		r.secPerMB[step], _ = median(v)
	}
	for kind, v := range perMBFetch {
		r.secPerMBFetch[kind], _ = median(v)
	}
	for step, v := range perCell {
		r.secPerCell[step], _ = median(v)
	}
	r.dbPerByte, _ = median(dbF)
	r.dbPeakPerByte, _ = median(peakF)
	r.filteredPerByte, _ = median(filteredF)
	r.dbEnrichPerByte, _ = median(enrichF)

	// Before the first run of this version the import duration recorded by
	// the pipeline, scaled by the source size, stands for the import step.
	if _, ok := r.secPerMB[StepOSMImport]; !ok {
		var v float64
		err := q.QueryRow(ctx, `
			SELECT COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY import_duration_s / (pbf_size_bytes / 1048576.0)), 0)
			  FROM osm_import_regions
			 WHERE status = 'imported' AND import_duration_s > 0 AND pbf_size_bytes > 0`).Scan(&v)
		if err != nil {
			return rates{}, fmt.Errorf("plan: import durations: %w", err)
		}
		if v > 0 {
			r.secPerMB[StepOSMImport] = v
		}
	}
	// Cell sizes vary by a factor of ten with terrain and road density: the
	// median stands only on enough cells, so that one large cell (an
	// adopted alpine tile, say) does not decide the estimate of every area.
	rows, err := q.Query(ctx, `
		SELECT kind, percentile_cont(0.5) WITHIN GROUP (ORDER BY size_bytes)
		  FROM geo_artifacts WHERE state = 'present' AND size_bytes > 0
		 GROUP BY kind HAVING count(*) >= $1`, minCellsForMedian)
	if err != nil {
		return rates{}, fmt.Errorf("plan: cell sizes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k string
			v float64
		)
		if err := rows.Scan(&k, &v); err != nil {
			return rates{}, err
		}
		r.bytesPerCell[CellKind(k)] = v
	}
	return r, rows.Err()
}
