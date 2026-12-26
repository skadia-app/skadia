package elevfilter

import (
	"cmp"
	"math"
	"slices"
)

const (
	resampleIntervalM = 5.0 // uniform resampling distance in meters
	sgWindowResampled = 21  // SG window size in resampled points = 105m
	sgPolyResampled   = 2   // quadratic polynomial (not cubic — avoids overfitting)

	// One extra centre for interpolation, plus half a filter window at each end.
	gridBlockSize = 256

	// Keep global index arithmetic (including the window) safe on 32-bit hosts.
	// Only the block, never the entire logical grid, is allocated.
	maxGridIndex = 1 << 30
)

// ValidImportDistance accepts up to a million km per recording (about 25 trips
// around Earth), leaving room for multi-year journeys. This sanity check is
// independent of the smoothing buffer. The range excludes NaN and infinities.
func ValidImportDistance(meters float64) bool {
	return meters >= 0 && meters <= 1_000_000_000
}

func resampleCount(distances []float64) int {
	if len(distances) < 3 {
		return 0
	}
	start := distances[0]
	span := distances[len(distances)-1] - start
	if !(span > 0 && span <= maxGridIndex*resampleIntervalM) {
		return 0
	}
	for _, d := range distances[1 : len(distances)-1] {
		if !(math.Abs(d-start) <= maxGridIndex*resampleIntervalM) {
			return 0
		}
	}
	return max(2, int(span/resampleIntervalM)+1)
}

// SmoothElevation resamples elevation to uniform 5m distance intervals,
// applies a Savitzky-Golay filter, and maps results back to original indices.
// When the distances cannot be resampled, it returns an unchanged copy.
//
// The resampling step solves the fundamental problem that SG filters assume
// uniform point spacing. GPS data has variable spacing (1Hz Garmin vs. Smart
// Recording), making point-count-based windows unreliable.
//
// Algorithm:
//
//	Phase 1: Linear interpolation to 5m grid
//	Phase 2: SG filter (window=21 = 105m, poly=2)
//	Phase 3: Linear interpolation back to original distance positions
func SmoothElevation(altitudes, distances []float64) []float64 {
	n := len(altitudes)
	if len(distances) != n {
		return slices.Clone(altitudes)
	}
	numResampled := resampleCount(distances)
	if numResampled == 0 {
		return slices.Clone(altitudes)
	}

	window := min(sgWindowResampled, numResampled)
	if window%2 == 0 {
		window--
	}
	if window < 3 {
		return slices.Clone(altitudes)
	}

	// Process requested grid positions in order even for a counter that went
	// backwards. Keep the original interpolation source and result order.
	var order []int
	if !slices.IsSorted(distances) {
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int { return cmp.Compare(distances[a], distances[b]) })
	}

	last := numResampled - 1
	coeffs := sgCoefficients(window, sgPolyResampled)
	var filtered [gridBlockSize + 1]float64
	result := make([]float64, n)
	first, source := -gridBlockSize, 0
	for k := range n {
		i := k
		if order != nil {
			i = order[k]
		}
		pos := (distances[i] - distances[0]) / resampleIntervalM
		index := int(pos)
		lo := min(last, max(0, index))
		if lo >= first+gridBlockSize {
			// Start at the next requested sample, skipping any empty blocks.
			first = lo
			source = filterBlock(altitudes, distances, coeffs, source, first, last, filtered[:])
		}
		j := lo - first
		if index < 0 || index >= last {
			result[i] = filtered[j]
		} else {
			frac := pos - float64(lo)
			result[i] = filtered[j]*(1-frac) + filtered[j+1]*frac
		}
	}
	return result
}

// filterBlock includes the neighbours of every requested centre, so reflection
// applies only at the two ends of the full track. Grid indices stay global.
func filterBlock(altitudes, distances, coeffs []float64, source, first, last int, filtered []float64) int {
	half := len(coeffs) / 2
	end := min(first+gridBlockSize, last)
	left, right := max(0, first-half), min(last, end+half)
	var grid [gridBlockSize + sgWindowResampled]float64
	nextSource := source
	for i := left; i <= right; i++ {
		target := distances[0] + float64(i)*resampleIntervalM
		for source < len(distances)-2 && distances[source+1] < target {
			source++
		}
		// The next block can reuse the cursor at the start of the overlap.
		if i == end-half {
			nextSource = source
		}
		segLen := distances[source+1] - distances[source]
		if segLen <= 0 {
			grid[i-left] = altitudes[source]
		} else {
			t := (target - distances[source]) / segLen
			t = max(0, min(1, t))
			grid[i-left] = altitudes[source]*(1-t) + altitudes[source+1]*t
		}
	}
	sgFilter(grid[:right-left+1], coeffs, first-left, filtered[:end-first+1])
	return nextSource
}

// DetectElevationSource estimates whether altitude data is from a barometric
// altimeter, DEM, or GPS-only based on the noise signature.
//
// The heuristic computes the median of absolute point-to-point altitude deltas
// (excluding stationary points where distance < 1m):
//   - < 0.5m -> barometric (very smooth, drift but no spikes)
//   - < 2.0m -> likely barometric or DEM
//   - >= 2.0m -> GPS-only (noisy, +/-5-15m random jumps)
//
// Flat terrain fallback: if >80% of deltas are < 0.1m, the source is
// indistinguishable -> returns "flat" (use conservative 3m threshold).
func DetectElevationSource(altitudes, distances []float64) string {
	n := len(altitudes)
	if n < 10 {
		return "unknown"
	}

	var deltas []float64
	var tinyCount int
	for i := 1; i < n; i++ {
		segDist := distances[i] - distances[i-1]
		if segDist < 1.0 {
			continue // skip stationary points
		}
		d := math.Abs(altitudes[i] - altitudes[i-1])
		deltas = append(deltas, d)
		if d < 0.1 {
			tinyCount++
		}
	}
	if len(deltas) < 5 {
		return "unknown"
	}

	// Flat terrain: >80% of deltas are < 0.1m
	if float64(tinyCount)/float64(len(deltas)) > 0.8 {
		return "flat"
	}

	slices.Sort(deltas)
	median := deltas[len(deltas)/2]

	switch {
	case median < 0.5:
		return "barometric"
	case median < 2.0:
		return "likely_barometric"
	default:
		return "gps_only"
	}
}

// HysteresisThreshold returns the elevation change threshold below which
// altitude fluctuations are ignored for gain/loss summation.
func HysteresisThreshold(source string) float64 {
	switch source {
	case "barometric", "likely_barometric":
		return 2.0
	case "dem":
		return 3.0
	case "gps_only":
		return 5.0
	case "flat":
		return 3.0 // conservative default for indistinguishable sources
	default:
		return 3.0
	}
}

// HysteresisGainLoss computes elevation gain and loss using a deadband
// threshold. Altitude fluctuations below the threshold are ignored, which
// prevents noise from being double-counted as both gain and loss.
//
// The caller chooses the threshold based on altitude source and desired
// noise tolerance.
func HysteresisGainLoss(smoothed []float64, threshold float64) (gain, loss float64) {
	if len(smoothed) < 2 {
		return 0, 0
	}
	refAlt := smoothed[0]
	for i := 1; i < len(smoothed); i++ {
		delta := smoothed[i] - refAlt
		if delta > threshold {
			gain += delta
			refAlt = smoothed[i]
		} else if delta < -threshold {
			loss -= delta // loss is positive
			refAlt = smoothed[i]
		}
	}
	return
}

// hysteresisCumulative writes the running totals of HysteresisGainLoss into
// gain and loss (len(smoothed) each): the same deadband walk, summed in the
// same order, so the last entries equal HysteresisGainLoss exactly. A change
// is counted at the sample where it crosses the threshold.
func hysteresisCumulative(smoothed []float64, threshold float64, gain, loss []float64) {
	if len(smoothed) == 0 {
		return
	}
	var g, l float64
	refAlt := smoothed[0]
	for i := 1; i < len(smoothed); i++ {
		delta := smoothed[i] - refAlt
		if delta > threshold {
			g += delta
			refAlt = smoothed[i]
		} else if delta < -threshold {
			l -= delta
			refAlt = smoothed[i]
		}
		gain[i], loss[i] = g, l
	}
}

// sgFilter evaluates the centres starting at offset, reflecting at the edges.
func sgFilter(data, coeffs []float64, offset int, result []float64) {
	n := len(data)
	half := len(coeffs) / 2
	for i := range result {
		val := 0.0
		for j, c := range coeffs {
			idx := offset + i - half + j
			if idx < 0 {
				idx = -idx - 1
			}
			if idx >= n {
				idx = 2*(n-1) - idx
			}
			val += c * data[idx]
		}
		result[i] = val
	}
}

// sgCoefficients computes the Savitzky-Golay convolution coefficients for the
// center point of a window of size `window` and polynomial order `polyOrder`.
//
// Method: least-squares polynomial fit via normal equations.
func sgCoefficients(window, polyOrder int) []float64 {
	half := window / 2
	m := polyOrder + 1 // number of basis polynomials

	// Build Vandermonde matrix A (window × m): A[i][k] = (i-half)^k
	A := make([][]float64, window)
	for i := range window {
		x := float64(i - half)
		A[i] = make([]float64, m)
		xk := 1.0
		for k := range m {
			A[i][k] = xk
			xk *= x
		}
	}

	// Compute A^T A (m × m)
	AtA := make([][]float64, m)
	for i := range m {
		AtA[i] = make([]float64, m)
		for j := range m {
			for r := range window {
				AtA[i][j] += A[r][i] * A[r][j]
			}
		}
	}

	// Compute (A^T A)^{-1} via Gaussian elimination with partial pivoting.
	inv := matInverse(AtA, m)

	// The filter coefficients for center point (position 0) are:
	// c[j] = sum_k inv[0][k] * A[j][k]   (k=0..m-1, j=0..window-1)
	coeffs := make([]float64, window)
	for j := range window {
		for k := range m {
			coeffs[j] += inv[0][k] * A[j][k]
		}
	}
	return coeffs
}

// matInverse computes the inverse of an m×m matrix using Gaussian elimination
// with partial pivoting. Returns an m×m inverse matrix.
func matInverse(a [][]float64, m int) [][]float64 {
	// Augment with identity.
	aug := make([][]float64, m)
	for i := range m {
		aug[i] = make([]float64, 2*m)
		copy(aug[i], a[i])
		aug[i][m+i] = 1.0
	}

	// Forward elimination.
	for col := range m {
		// Find pivot.
		pivot := col
		maxVal := math.Abs(aug[col][col])
		for row := col + 1; row < m; row++ {
			if v := math.Abs(aug[row][col]); v > maxVal {
				maxVal = v
				pivot = row
			}
		}
		aug[col], aug[pivot] = aug[pivot], aug[col]

		// Scale pivot row.
		scale := aug[col][col]
		if math.Abs(scale) < 1e-14 {
			continue
		}
		for j := range 2 * m {
			aug[col][j] /= scale
		}

		// Eliminate column.
		for row := range m {
			if row == col {
				continue
			}
			factor := aug[row][col]
			for j := range 2 * m {
				aug[row][j] -= factor * aug[col][j]
			}
		}
	}

	// Extract inverse.
	inv := make([][]float64, m)
	for i := range m {
		inv[i] = make([]float64, m)
		copy(inv[i], aug[i][m:])
	}
	return inv
}
