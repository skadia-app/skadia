package lifts

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// Recompute from the first valid point, independently of any earlier probe.
func referencePath(rows []StreamPoint) (distance, straight, sinuosity float64, hasPosition bool) {
	var first, last StreamPoint
	for _, point := range rows {
		if point.Lat == nil || point.Lng == nil {
			continue
		}
		if !hasPosition {
			first = point
			hasPosition = true
		} else {
			distance += Haversine(*last.Lat, *last.Lng, *point.Lat, *point.Lng)
		}
		last = point
	}
	if hasPosition {
		straight = Haversine(*first.Lat, *first.Lng, *last.Lat, *last.Lng)
	}
	return distance, straight, distance / math.Max(straight, 1), hasPosition
}

func generatedPath(rng *rand.Rand, track int) []StreamPoint {
	rows := make([]StreamPoint, 2+rng.IntN(160))
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range rows {
		now = now.Add(time.Second)
		if i > 0 && i%17 == 0 {
			now = rows[i-1].Time
		} else if i%29 == 0 {
			now = now.Add(2 * time.Minute)
		}
		rows[i].Time = now
		if rng.IntN(4) != 0 {
			rows[i].AltitudeM = new(500 + float64(i))
		}
		if track == 0 || rng.IntN(4) == 0 {
			continue
		}
		rows[i].Lat = new(10 + (float64(i)+rng.Float64())/50000)
		rows[i].Lng = new(20 + rng.Float64()/50000)
		switch track % 8 {
		case 1:
			rows[i].Lat, rows[i].Lng = new(10.0), new(20+rng.Float64()/1e7)
		case 2:
			if i%13 == 0 {
				rows[i].Lat = new(math.NaN())
			}
		case 3:
			if i%11 == 0 {
				rows[i].Lng = new(math.Inf(-1))
			}
		}
	}
	return rows
}

func TestWindowPathMatchesFullRecalculation(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 37))
	cfg := DefaultDetectorConfig("ski")
	for track := range 128 {
		rows := generatedPath(rng, track)
		for start := 0; start < len(rows)-1; start += 7 {
			end := min(start+1+rng.IntN(30), len(rows)-1)
			path := computeStats(rows, start, end, cfg).windowPath
			next := end + 1
			for {
				check := func(name string, got, want float64) {
					t.Helper()
					if math.Float64bits(got) != math.Float64bits(want) {
						t.Fatalf("track %d [%d,%d] %s: got %x want %x", track, start, end, name, math.Float64bits(got), math.Float64bits(want))
					}
				}
				distance, straight, sin, valid := referencePath(rows[start : end+1])
				s := computeStats(rows, start, end, cfg)
				check("distance", s.cumDist, distance)
				check("straight", s.straight, straight)
				check("sinuosity", s.sinuosity, sin)

				if !valid {
					sin = 1 // Only probes treat an empty path as straight.
				}
				probe := path.probe(rows, start, end, next)
				check("running distance", path.cumDist, distance)
				check("running sinuosity", probe, sin)
				check("fresh probe", windowSinuosity(rows, start, end), sin)

				if end == len(rows)-1 {
					break
				}
				next = end + 1
				end = min(next+rng.IntN(60), len(rows)-1)
			}
		}
	}
}

func TestWindowSinuosityShortWindows(t *testing.T) {
	rows := []StreamPoint{{Lat: new(10.0)}, {Lng: new(20.0)}, {Lat: new(10.0), Lng: new(20.0)}}
	for _, tc := range []struct {
		start, end int
		want       float64
	}{
		{-1, 2, 1}, {0, 3, 1}, {0, 1, 1}, {0, 2, 0}, {2, 2, 1},
	} {
		if got := windowSinuosity(rows, tc.start, tc.end); math.Float64bits(got) != math.Float64bits(tc.want) {
			t.Errorf("[%d,%d]: got %v want %v", tc.start, tc.end, got, tc.want)
		}
	}
}

// The limit lies on the last bit of the correct value, so extendCandidate must
// hand every sample of the window to the running path exactly once.
func TestExtendCandidateProbesTheWholePath(t *testing.T) {
	const probes = 3
	cfg := DefaultDetectorConfig("ski")
	first := cfg.WindowDurationS
	b := newGateStreamBuilder()
	b.addCustom(first+30*probes, func(i int) (float64, float64, float64, float64) {
		// Every sample is a corner, and the corners get sharper.
		dy := 0.01 * float64(i)
		if i%2 == 0 {
			dy = -dy
		}
		return 6, dy, 0, 6
	})
	b.add(120, 6, 0, 0, 6)

	ws := computeStats(b.rows, 0, first, cfg)
	for probe := 1; probe <= probes; probe++ {
		at := first + 30*probe
		_, _, limit, _ := referencePath(b.rows[:at+1])

		cfg.BidirSinuosityMax = math.Nextafter(limit, 0)
		if end := extendCandidate(b.rows, 0, first, "bidir", ws, cfg); end > at {
			t.Errorf("probe %d: end = %d with a limit just below the value, want at most %d", probe, end, at)
		}
		cfg.BidirSinuosityMax = limit
		if end := extendCandidate(b.rows, 0, first, "bidir", ws, cfg); end <= at {
			t.Errorf("probe %d: end = %d with a limit equal to the value, want more than %d", probe, end, at)
		}
	}
}
