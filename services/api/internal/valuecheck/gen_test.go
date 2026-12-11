package valuecheck

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic track generators. The origin is an arbitrary synthetic point;
// positions are given as east/north offsets in metres from it.

const (
	genLat0 = 10.0
	genLng0 = 20.0
)

var genT0 = time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)

// genPos is one synthetic sample: seconds after genT0 and an offset in metres.
type genPos struct {
	sec          float64
	east, north  float64
	noGPS        bool
	accuracyM    int16
	hasAccuracy  bool
	altitudeM    float64
	hasAltitude  bool
	deviceDistM  float64
	hasDeviceDst bool
}

func genLatLng(east, north float64) (lat, lng float64) {
	lat = genLat0 + north/geo.MetersPerDegreeLat
	lng = genLng0 + east/(geo.MetersPerDegreeLat*math.Cos(genLat0*math.Pi/180))
	return lat, lng
}

func genTime(sec float64) time.Time {
	return genT0.Add(time.Duration(sec * float64(time.Second)))
}

func genPoints(ps []genPos) []model.StreamPoint {
	out := make([]model.StreamPoint, len(ps))
	for i, p := range ps {
		sp := model.StreamPoint{Time: genTime(p.sec)}
		if !p.noGPS {
			lat, lng := genLatLng(p.east, p.north)
			sp.Lat, sp.Lng = &lat, &lng
		}
		if p.hasAccuracy {
			a := p.accuracyM
			sp.GpsAccuracyM = &a
		}
		if p.hasAltitude {
			a := p.altitudeM
			sp.AltitudeM = &a
		}
		if p.hasDeviceDst {
			d := p.deviceDistM
			sp.DistanceM = &d
		}
		out[i] = sp
	}
	return out
}

// genLine moves north at speedMS from (east0, north0), one sample every
// stepS seconds, starting at sec0, for n samples.
func genLine(sec0, stepS float64, n int, east0, north0, speedMS float64) []genPos {
	out := make([]genPos, n)
	for i := range n {
		dt := float64(i) * stepS
		out[i] = genPos{sec: sec0 + dt, east: east0, north: north0 + speedMS*dt}
	}
	return out
}

// genStationary stays around (east0, north0) for n samples with a slow,
// bounded wander (amplitude about 4 m) plus small white noise, the way a
// receiver drifts while standing still.
func genStationary(sec0, stepS float64, n int, east0, north0 float64, seed uint64) []genPos {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	out := make([]genPos, n)
	for i := range n {
		t := sec0 + float64(i)*stepS
		e := 3*math.Sin(t/37) + 1.5*math.Sin(t/11+1) + r.NormFloat64()*0.7
		nn := 3*math.Cos(t/41) + 1.5*math.Cos(t/13+2) + r.NormFloat64()*0.7
		out[i] = genPos{sec: t, east: east0 + e, north: north0 + nn}
	}
	return out
}

func genInput(ps []genPos) Input {
	pts := genPoints(ps)
	return Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time}
}

func lastPos(ps []genPos) genPos { return ps[len(ps)-1] }

func relErr(got, want float64) float64 { return math.Abs(got-want) / want }
