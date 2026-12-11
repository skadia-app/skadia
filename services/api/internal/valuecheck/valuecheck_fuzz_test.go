package valuecheck

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Fuzz tests for the pure value-check entry points.
//
// The fuzz bytes are decoded deterministically into an Input (see
// fuzzDecoder). Every target asserts the same families of invariants:
//
//   - no panic;
//   - the input is not modified;
//   - the same input gives the same output;
//   - outputs are finite, non-negative where they are distances, times,
//     gains or losses, and cumulative series are non-decreasing;
//   - per-point series are aligned to Input.Points.
//
// Finiteness is asserted only when the decoded input has no non-finite value
// in a field the package does not guard. NaN or infinite positions and NaN
// altitudes are guarded (validPosition, altitudeRuns) and always generated.
// Infinite altitudes, device distances, speeds and file values are
// generated only when the decoder's hostile flag is set, and then only the
// panic, purity and alignment invariants apply.
//
// Run modes (from services/api):
//
//	go test ./internal/valuecheck/                                   # seed-only regression mode
//	go test ./internal/valuecheck/ -run '^$' -fuzz=FuzzCheck -fuzztime=3m
//
// Crash inputs land under testdata/fuzz/<FuzzName>/ and become permanent
// regression seeds.

const fuzzMaxPoints = 160

// fuzzDecoder reads fuzz bytes; past the end it yields zeros, so every
// byte string decodes to some input.
type fuzzDecoder struct {
	b []byte
	i int
}

func (d *fuzzDecoder) u8() byte {
	if d.i >= len(d.b) {
		d.i++
		return 0
	}
	v := d.b[d.i]
	d.i++
	return v
}

func (d *fuzzDecoder) i8() float64 { return float64(int8(d.u8())) }

func (d *fuzzDecoder) remaining() int { return max(0, len(d.b)-d.i) }

// fuzzCase is a decoded input plus whether all its unguarded numeric fields
// are finite.
type fuzzCase struct {
	in     Input
	finite bool
	hostil bool
}

// decodeInput builds an Input from the decoder.
func decodeInput(d *fuzzDecoder) fuzzCase {
	hdr := d.u8()
	fc := fuzzCase{finite: true, hostil: hdr&1 != 0}
	n := min(int(d.u8())%(fuzzMaxPoints+1), d.remaining()/3+1)

	t := genT0
	east, north := 0.0, 0.0
	alt, dev := 100.0, 0.0
	pts := make([]model.StreamPoint, 0, n)
	for range n {
		tb, mag := d.u8(), d.u8()
		switch tb & 7 {
		case 0: // same timestamp as the previous point
		case 1: // backward step
			t = t.Add(-time.Duration(1+int(mag)%60) * time.Second)
		case 2: // gap beyond the gap threshold
			t = t.Add(time.Duration(300+int(mag)*10) * time.Second)
		case 3: // sub-second step
			t = t.Add(time.Duration(1+int(mag)%9) * 100 * time.Millisecond)
		default:
			t = t.Add(time.Duration(1+int(mag)%10) * time.Second)
		}
		p := model.StreamPoint{Time: t}
		if tb&0x80 != 0 && tb&0x40 != 0 {
			p.Time = time.Time{} // zero time
		}

		pb := d.u8()
		dx, dy := d.i8()*0.5, d.i8()*0.5
		switch pb & 15 {
		case 0: // no position
		case 1: // lat only
			lat := genLat0
			p.Lat = &lat
		case 2: // NaN latitude
			lat, lng := math.NaN(), genLng0
			p.Lat, p.Lng = &lat, &lng
		case 3: // infinite longitude
			lat, lng := genLat0, math.Inf(1)
			p.Lat, p.Lng = &lat, &lng
		case 4: // out of range
			lat, lng := 95+float64(pb>>4), -181.0
			p.Lat, p.Lng = &lat, &lng
		case 5: // null island
			lat, lng := 0.0, 0.0
			p.Lat, p.Lng = &lat, &lng
		case 6: // teleport
			east += dx * 400
			north += dy * 400
			lat, lng := genLatLng(east, north)
			p.Lat, p.Lng = &lat, &lng
		default:
			east += dx
			north += dy
			lat, lng := genLatLng(east, north)
			p.Lat, p.Lng = &lat, &lng
		}

		fb := d.u8()
		ab, vb, sb := d.u8(), d.u8(), d.u8()
		if fb&1 != 0 {
			alt += float64(int8(ab)) * 0.2
			a := alt
			switch {
			case fb&2 != 0 && ab&1 == 0:
				a = math.NaN()
			case fb&2 != 0 && fc.hostil:
				a = math.Inf(int(ab&2) - 1)
				fc.finite = false
			}
			p.AltitudeM = &a
		}
		if fb&4 != 0 {
			dev += float64(vb) * 0.3
			if fb&0x80 != 0 {
				dev = 0 // counter restart
			}
			v := dev
			if fc.hostil && vb == 255 {
				v = math.NaN()
				fc.finite = false
			}
			p.DistanceM = &v
		}
		if fb&8 != 0 {
			v := float64(sb) * 0.1
			if fb&0x20 != 0 {
				v = -v
			}
			if fc.hostil && sb == 255 {
				v = math.Inf(1)
				fc.finite = false
			}
			p.SpeedMS = &v
		}
		if fb&0x10 != 0 {
			a := int16(sb) - 20
			p.GpsAccuracyM = &a
		}
		if fb&0x40 != 0 && len(pts) > 0 {
			prev := pts[len(pts)-1]
			prev.Time = p.Time // exact duplicate row
			if tb&7 == 0 {
				p = prev
			}
		}
		pts = append(pts, p)
	}

	fc.in = Input{Points: pts, WindowEdited: hdr&0x80 != 0}
	span := time.Duration(max(n, 1)) * 10 * time.Second
	if hdr&2 != 0 {
		fc.in.Start = genT0.Add(time.Duration(int8(d.u8())) * span / 128)
	}
	if hdr&4 != 0 {
		fc.in.End = genT0.Add(time.Duration(int8(d.u8())) * span / 128)
	}
	fc.in.Paused = decodeRanges(d, int(hdr>>3)&3, span)
	fc.in.Lifts = decodeRanges(d, int(hdr>>5)&3, span)
	return fc
}

// decodeRanges decodes n ranges; a range may be empty or reversed.
func decodeRanges(d *fuzzDecoder, n int, span time.Duration) []TimeRange {
	var out []TimeRange
	for range n {
		s, l := d.u8(), d.u8()
		start := genT0.Add(time.Duration(s) * span / 255)
		out = append(out, TimeRange{Start: start, End: start.Add(time.Duration(int8(l)) * span / 255)})
	}
	return out
}

func fuzzSeedBytes() [][]byte {
	// A steady walk north, a stop, a gap, a backward step, and hostile
	// positions; written as raw decoder input.
	walk := []byte{0, 40}
	for i := range 40 {
		walk = append(walk, 4, 0, 7, 0, 4, 0, 1, byte(i), 3, 0)
	}
	hostile := []byte{1 | 2 | 4 | 8 | 0x10, 30}
	for i := range 30 {
		hostile = append(hostile, byte(i%8), byte(i*7), byte(i%16), byte(i*3), byte(i*5), byte(i*11), byte(i*13), byte(i), byte(i*17), 255)
	}
	return [][]byte{
		nil,
		{0, 0},
		walk,
		hostile,
		{0x7f, 8, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		{0x01, 3, 5, 0, 2, 1, 1, 1, 0xff, 0xff, 0xff, 0xff, 0x82, 0, 3, 0, 3, 0, 0xc3, 0, 1, 0, 0, 0, 0, 0},
	}
}

// --- helpers ---

func allFinite(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

func nonDecreasing(vs []float64) bool {
	for i := 1; i < len(vs); i++ {
		if vs[i] < vs[i-1] {
			return false
		}
	}
	return true
}

func fmtPF(vs []*float64) string {
	var sb strings.Builder
	for _, v := range vs {
		if v == nil {
			sb.WriteString("nil,")
			continue
		}
		sb.WriteString(strconv.FormatUint(math.Float64bits(*v), 16))
		sb.WriteByte(',')
	}
	return sb.String()
}

// snapshot is a NaN-safe text form of an Input.
func snapshot(in Input) string {
	var sb strings.Builder
	f := func(p *float64) {
		if p == nil {
			sb.WriteString("nil ")
			return
		}
		sb.WriteString(strconv.FormatUint(math.Float64bits(*p), 16))
		sb.WriteByte(' ')
	}
	for _, p := range in.Points {
		fmt.Fprintf(&sb, "%d ", p.Time.UnixNano())
		f(p.Lat)
		f(p.Lng)
		f(p.AltitudeM)
		f(p.SpeedMS)
		f(p.DistanceM)
		if p.GpsAccuracyM != nil {
			fmt.Fprintf(&sb, "%d;", *p.GpsAccuracyM)
		} else {
			sb.WriteString("nil;")
		}
	}
	fmt.Fprintf(&sb, "%v|%v|%v|%v|%v", in.Start, in.End, in.Paused, in.Lifts, in.WindowEdited)
	return sb.String()
}

func requireUnchanged(t *testing.T, in Input, before string) {
	t.Helper()
	if after := snapshot(in); after != before {
		t.Fatalf("input was modified")
	}
}

// checkDistanceResult asserts the invariants of a cleaned distance.
func checkDistanceResult(t *testing.T, in Input, d DistanceResult, finite bool) {
	t.Helper()
	n := len(in.Points)
	if len(d.CumulativeM) != n || len(d.Accepted) != n {
		t.Fatalf("CleanGPSDistance: len cum=%d accepted=%d, want %d", len(d.CumulativeM), len(d.Accepted), n)
	}
	if finite {
		if !allFinite(d.TotalM, d.RejectedShare, d.LowerBoundM, d.BridgedM, d.LiftM, d.LiftBridgedM, d.LowerBoundLiftM) || !allFinite(d.CumulativeM...) {
			t.Fatalf("CleanGPSDistance: non-finite value: %+v", d)
		}
	}
	if !finite {
		return
	}
	if d.TotalM < 0 || d.BridgedM < 0 || d.LiftM < 0 || d.LiftBridgedM < 0 || d.LowerBoundM < 0 || d.LowerBoundLiftM < 0 {
		t.Fatalf("CleanGPSDistance: negative distance: %+v", d)
	}
	if n > 0 && d.CumulativeM[0] < 0 || !nonDecreasing(d.CumulativeM) {
		t.Fatalf("CleanGPSDistance: cumulative distance is not non-decreasing: %v", d.CumulativeM)
	}
	if n > 0 && d.CumulativeM[n-1] != d.TotalM {
		t.Fatalf("CleanGPSDistance: last cumulative %v != TotalM %v", d.CumulativeM[n-1], d.TotalM)
	}
	if d.RejectedShare < 0 || d.RejectedShare > 1 || d.FixCount < 0 || d.FixCount > n {
		t.Fatalf("CleanGPSDistance: share %v or fix count %d out of range", d.RejectedShare, d.FixCount)
	}
	for i, a := range d.Accepted {
		if a && !validPosition(&in.Points[i]) {
			t.Fatalf("CleanGPSDistance: point %d accepted without a usable position", i)
		}
	}
	for _, w := range d.StopWindows {
		if w.End.Before(w.Start) {
			t.Fatalf("CleanGPSDistance: reversed stop window %v", w)
		}
	}
}

func checkSeries(t *testing.T, name string, s []float64, n int, finite bool) {
	t.Helper()
	if len(s) != n {
		t.Fatalf("%s: len %d, want %d", name, len(s), n)
	}
	if !finite {
		return
	}
	if !allFinite(s...) {
		t.Fatalf("%s: non-finite value: %v", name, s)
	}
	if n > 0 && s[0] < 0 || !nonDecreasing(s) {
		t.Fatalf("%s: not non-negative and non-decreasing: %v", name, s)
	}
}

func checkPointSeries(t *testing.T, name string, s []*float64, n int, finite bool, lo, hi float64) {
	t.Helper()
	if len(s) != n {
		t.Fatalf("%s: len %d, want %d", name, len(s), n)
	}
	if !finite {
		return
	}
	for i, v := range s {
		if v == nil {
			continue
		}
		if !allFinite(*v) || *v < lo || *v > hi {
			t.Fatalf("%s[%d] = %v outside [%v, %v]", name, i, *v, lo, hi)
		}
	}
}

// --- targets ---

// FuzzDerive covers the per-point and total derivations: the device and GPS
// cumulative distance, elevation, effective points, speeds, grades and
// scaling.
func FuzzDerive(f *testing.F) {
	for _, s := range fuzzSeedBytes() {
		f.Add(s, uint8(0), 1234.5)
	}
	f.Fuzz(func(t *testing.T, data []byte, mode uint8, target float64) {
		d := &fuzzDecoder{b: data}
		fc := decodeInput(d)
		in, fin := fc.in, fc.finite
		n := len(in.Points)
		snap := snapshot(in)

		dev := DeviceCumulative(in)
		checkSeries(t, "DeviceCumulative", dev, n, fin)
		if again := DeviceCumulative(in); !slices.EqualFunc(dev, again, floatBitsEq) {
			t.Fatalf("DeviceCumulative is not deterministic")
		}

		isDEM := mode&1 != 0
		dist := CleanGPSDistance(in, MotionOptionsForInput(in, isDEM))
		checkDistanceResult(t, in, dist, fin)
		if fmt.Sprint(dist) != fmt.Sprint(CleanGPSDistance(in, MotionOptionsForInput(in, isDEM))) {
			t.Fatalf("CleanGPSDistance is not deterministic")
		}
		if fin && MotionOptionsForInput(in, isDEM) != MotionOptionsFor(DeriveElevation(in, isDEM)) {
			t.Fatalf("MotionOptionsForInput differs from MotionOptionsFor(DeriveElevation)")
		}

		er := DeriveElevation(in, isDEM)
		if fmt.Sprint(er) != fmt.Sprint(DeriveElevation(in, isDEM)) {
			t.Fatalf("DeriveElevation is not deterministic")
		}
		if fin && er.Available && !allFinite(er.GainM, er.LossM, er.LooseGainM, er.LooseLossM, er.MaxRiseM, er.MaxDropM, er.GainBoundM, er.LossBoundM) {
			t.Fatalf("DeriveElevation: non-finite value: %+v", er)
		}
		if fin && (er.GainM < 0 || er.LossM < 0 || er.LooseGainM < 0 || er.LooseLossM < 0 || er.MaxRiseM < 0 || er.MaxDropM < 0 || er.GainBoundM < 0 || er.LossBoundM < 0) {
			t.Fatalf("DeriveElevation: negative value: %+v", er)
		}
		if g, l, ok := ElevationCumulative(in); ok != er.Available {
			t.Fatalf("ElevationCumulative ok=%v, DeriveElevation available=%v", ok, er.Available)
		} else if ok {
			checkSeries(t, "ElevationCumulative gain", g, n, fin)
			checkSeries(t, "ElevationCumulative loss", l, n, fin)
			if fin && n > 0 && (g[n-1] != er.GainM || l[n-1] != er.LossM) {
				t.Fatalf("ElevationCumulative ends at %v/%v, DeriveElevation has %v/%v", g[n-1], l[n-1], er.GainM, er.LossM)
			}
		}

		for _, src := range []Source{SourceFile, SourceGPS, SourceGroup, Source("")} {
			opt := EffectiveOptions{Distance: src, GroupTargetM: target, AltitudeIsDEM: isDEM, DeriveGrade: mode&2 != 0, SpeedWindow: int(int8(mode >> 2))}
			ep, dr := DeriveEffectiveWithDistance(in, opt)
			ep2 := DeriveEffective(in, opt)
			if ep.OK != ep2.OK || ep.TotalM != ep2.TotalM && allFinite(ep.TotalM) || fmtPF(ep.SpeedMS) != fmtPF(ep2.SpeedMS) || fmtPF(ep.GradePct) != fmtPF(ep2.GradePct) || !slices.EqualFunc(ep.CumulativeM, ep2.CumulativeM, floatBitsEq) {
				t.Fatalf("DeriveEffective(%q) differs from DeriveEffectiveWithDistance", src)
			}
			if (dr == nil) != (src != SourceGPS && src != SourceGroup) {
				t.Fatalf("DeriveEffectiveWithDistance(%q): distance result presence = %v", src, dr != nil)
			}
			tfin := fin && allFinite(target) && target >= 0
			if ep.CumulativeM != nil {
				if !ep.OK {
					t.Fatalf("DeriveEffective(%q): cumulative distance without OK", src)
				}
				checkSeries(t, "effective cumulative", ep.CumulativeM, n, tfin)
				if tfin && ep.TotalM != slices.Max(append([]float64{0}, ep.CumulativeM...)) {
					t.Fatalf("DeriveEffective(%q): TotalM %v != max cumulative", src, ep.TotalM)
				}
				if tfin && src == SourceGroup && n > 0 && math.Abs(ep.TotalM-target) > 1e-6*max(1, target) {
					t.Fatalf("DeriveEffective(group): TotalM %v != target %v", ep.TotalM, target)
				}
				if tfin && src == SourceGPS && ep.TotalM != dr.TotalM {
					t.Fatalf("DeriveEffective(gps): TotalM %v != cleaned %v", ep.TotalM, dr.TotalM)
				}
				checkPointSeries(t, "effective speed", ep.SpeedMS, n, tfin, 0, math.MaxFloat64)
			} else if ep.SpeedMS != nil || ep.TotalM != 0 {
				t.Fatalf("DeriveEffective(%q): speed or total without cumulative distance", src)
			}
			if ep.GradePct != nil {
				if !opt.DeriveGrade {
					t.Fatalf("DeriveEffective(%q): grade without DeriveGrade", src)
				}
				checkPointSeries(t, "effective grade", ep.GradePct, n, tfin, -gradeClampPct, gradeClampPct)
			}
		}

		// Per-point derivations over caller-supplied cumulative series.
		window := int(int8(mode >> 2))
		speeds := PointSpeeds(in, dev, dist.StopWindows, window)
		checkPointSeries(t, "PointSpeeds", speeds, n, fin, 0, math.MaxFloat64)
		if fmtPF(speeds) != fmtPF(PointSpeeds(in, dev, dist.StopWindows, window)) {
			t.Fatalf("PointSpeeds is not deterministic")
		}
		grades := PointGrades(in, dist.CumulativeM)
		checkPointSeries(t, "PointGrades", grades, n, fin, -gradeClampPct, gradeClampPct)
		if fmtPF(grades) != fmtPF(PointGrades(in, dist.CumulativeM)) {
			t.Fatalf("PointGrades is not deterministic")
		}

		if scaled, ok := ScaleCumulative(dist.CumulativeM, target); ok {
			if fin && allFinite(target) && target >= 0 {
				checkSeries(t, "ScaleCumulative", scaled, n, true)
			}
		} else if fin && n > 0 && slices.Max(dist.CumulativeM) > 0 {
			t.Fatalf("ScaleCumulative: not ok for a positive cumulative distance")
		}

		requireUnchanged(t, in, snap)
	})
}

func floatBitsEq(a, b float64) bool { return math.Float64bits(a) == math.Float64bits(b) }

// FuzzRangeTotals covers RangeTotals and RecordingMovingTime.
func FuzzRangeTotals(f *testing.F) {
	for _, s := range fuzzSeedBytes() {
		f.Add(s, uint8(0xff), []byte{0, 255, 10, 20, 200, 30})
	}
	f.Fuzz(func(t *testing.T, data []byte, mode uint8, rb []byte) {
		d := &fuzzDecoder{b: data}
		fc := decodeInput(d)
		in, fin := fc.in, fc.finite
		n := len(in.Points)
		snap := snapshot(in)

		span := time.Duration(max(n, 1)) * 10 * time.Second
		rd := &fuzzDecoder{b: rb}
		var ranges []TimeRange
		for range int(rd.u8() % 6) {
			s, l := rd.u8(), rd.u8()
			start := genT0.Add(time.Duration(int8(s)) * span / 128)
			ranges = append(ranges, TimeRange{Start: start, End: start.Add(time.Duration(int8(l)) * span / 128)})
		}

		dist := CleanGPSDistance(in, MotionOptionsForInput(in, mode&4 != 0))
		mt := RecordingMovingTime(in, dist, MovingTimeOptions{PreferDeviceSpeed: mode&1 != 0})
		if mt != RecordingMovingTime(in, dist, MovingTimeOptions{PreferDeviceSpeed: mode&1 != 0}) && allFinite(mt.Seconds) {
			t.Fatalf("RecordingMovingTime is not deterministic")
		}
		if mt.Available && fin && (!allFinite(mt.Seconds) || mt.Seconds < 0) {
			t.Fatalf("RecordingMovingTime: %+v", mt)
		}
		if !mt.Available && (mt.Seconds != 0 || mt.Method != "") {
			t.Fatalf("RecordingMovingTime: unavailable result carries a value: %+v", mt)
		}

		opt := RangeOptions{MovingTime: mode&2 != 0, PreferDeviceSpeed: mode&1 != 0, Elevation: mode&8 != 0, AltitudeIsDEM: mode&4 != 0}
		if mode&0x10 != 0 {
			opt.CumulativeM = dist.CumulativeM
		}
		if mode&0x20 != 0 {
			opt.CumulativeM = DeviceCumulative(in)
		}
		if mode&0x40 != 0 {
			opt.SpeedMS = PointSpeeds(in, dist.CumulativeM, dist.StopWindows, 0)
		}
		if mode&0x80 != 0 {
			opt.Distance = &dist
		}
		got := RangeTotals(in, opt, ranges)
		if len(got) != len(ranges) {
			t.Fatalf("RangeTotals: %d results for %d ranges", len(got), len(ranges))
		}
		again := RangeTotals(in, opt, ranges)
		for i, rg := range ranges {
			a, b := got[i], again[i]
			if fmtPF([]*float64{a.DistanceM, a.MaxSpeedMS, a.MovingS, a.GainM, a.LossM}) != fmtPF([]*float64{b.DistanceM, b.MaxSpeedMS, b.MovingS, b.GainM, b.LossM}) {
				t.Fatalf("RangeTotals is not deterministic")
			}
			if rg.End.Before(rg.Start) {
				if a != (RangeTotal{}) {
					t.Fatalf("RangeTotals: reversed range %d derived %+v", i, a)
				}
				continue
			}
			if !fin {
				continue
			}
			for name, v := range map[string]*float64{"distance": a.DistanceM, "speed": a.MaxSpeedMS, "moving": a.MovingS, "gain": a.GainM, "loss": a.LossM} {
				if v != nil && (!allFinite(*v) || *v < 0) {
					t.Fatalf("RangeTotals range %d: %s = %v", i, name, *v)
				}
			}
			if opt.CumulativeM == nil && a.DistanceM != nil || opt.SpeedMS == nil && a.MaxSpeedMS != nil {
				t.Fatalf("RangeTotals: value without its input: %+v", a)
			}
			if !opt.MovingTime && a.MovingS != nil || !opt.Elevation && (a.GainM != nil || a.LossM != nil) {
				t.Fatalf("RangeTotals: value without its option: %+v", a)
			}
		}
		requireUnchanged(t, in, snap)
	})
}

// FuzzSelect covers the decision selection, including values outside the
// documented enumerations.
func FuzzSelect(f *testing.F) {
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0), uint8(0), uint8(0))
	f.Add(uint8(1), uint8(2), uint8(1), uint8(0), uint8(3), uint8(7))
	f.Add(uint8(255), uint8(255), uint8(255), uint8(255), uint8(255), uint8(255))
	origins := []DecisionOrigin{OriginUser, OriginDeviceRule, OriginAuto, "other"}
	sources := []Source{SourceFile, SourceGPS, SourceRecording, SourceDEM, SourceGroup, ""}
	policies := []DevicePolicy{PolicyNone, PolicyStrict, PolicyTrust, "other"}
	verdicts := []Verdict{VerdictImpossible, VerdictImpossibleUnverified, VerdictNotable, VerdictPlausible, VerdictUnknown, "other"}
	f.Fuzz(func(t *testing.T, ex, pol, ver, cand, flags, ov uint8) {
		in := SelectionInput{
			Policy:        policies[int(pol)%len(policies)],
			Verdict:       verdicts[int(ver)%len(verdicts)],
			Candidate:     sources[int(cand)%len(sources)],
			CandidateGood: flags&1 != 0,
			GlobalSwitch:  flags&2 != 0,
			HintOnly:      flags&4 != 0,
		}
		if ex%5 != 0 {
			in.Existing = &Decision{Origin: origins[int(ex)%len(origins)], Source: sources[int(ov)%len(sources)]}
		}
		got := Select(in)
		if got2 := Select(in); got.Action != got2.Action || got.Hint != got2.Hint || (got.Set == nil) != (got2.Set == nil) {
			t.Fatalf("Select is not deterministic")
		}
		if (got.Set != nil) != (got.Action == ActionSet) {
			t.Fatalf("Select: Set=%v with action %q", got.Set, got.Action)
		}
		switch got.Action {
		case ActionKeep:
			if in.Existing == nil || in.Existing.Origin != OriginUser || got.Hint != HintNone {
				t.Fatalf("Select: keep for %+v gives %+v", in, got)
			}
		case ActionSet:
			if got.Set.Source != in.Candidate || got.Set.Source == "" || !in.CandidateGood || in.HintOnly || got.Hint != HintNone {
				t.Fatalf("Select: set for %+v gives %+v", in, got)
			}
			if got.Set.Origin != OriginAuto && got.Set.Origin != OriginDeviceRule {
				t.Fatalf("Select: set with origin %q", got.Set.Origin)
			}
			if in.Policy == PolicyTrust || in.Verdict == VerdictPlausible || in.Verdict == VerdictUnknown {
				t.Fatalf("Select: set under trust or a harmless verdict: %+v", in)
			}
		case ActionRemove:
			if in.Existing == nil || in.Existing.Origin == OriginUser {
				t.Fatalf("Select: remove for %+v", in)
			}
		case ActionNone:
			if in.Existing != nil {
				t.Fatalf("Select: none with an existing decision: %+v", in)
			}
		default:
			t.Fatalf("Select: unknown action %q", got.Action)
		}
		if in.Existing != nil && in.Existing.Origin == OriginUser && got.Action != ActionKeep {
			t.Fatalf("Select: a user decision was not kept: %+v", in)
		}
	})
}

// FuzzCheck covers Check and SuggestedSource.
func FuzzCheck(f *testing.F) {
	for _, s := range fuzzSeedBytes() {
		f.Add(s, []byte{0xff, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30})
		f.Add(s, []byte{})
	}
	f.Fuzz(func(t *testing.T, data, meta []byte) {
		d := &fuzzDecoder{b: data}
		fc := decodeInput(d)
		in, fin := fc.in, fc.finite
		snap := snapshot(in)

		m := &fuzzDecoder{b: meta}
		present, flagsB, flagsC := m.u8(), m.u8(), m.u8()
		fval := func(b byte) float64 {
			v := float64(b) * 100
			switch {
			case b == 255 && fc.hostil:
				fin = false
				return math.NaN()
			case b == 254 && fc.hostil:
				fin = false
				return math.Inf(1)
			case b%5 == 0:
				return -v
			}
			return v
		}
		ci := CheckInput{
			Input: in,
			Flags: ActivityFlags{
				IsManual: flagsB&1 != 0, IsVirtual: flagsB&2 != 0, IsIndoor: flagsB&4 != 0,
				WaterSport: flagsB&8 != 0, OpenWater: flagsB&0x10 != 0,
				MultisportParent: flagsB&0x20 != 0, DistanceFromSensor: flagsB&0x40 != 0,
			},
			AltitudeIsDEM: flagsB&0x80 != 0,
			LiftInclusion: []LiftInclusion{"", LiftsIncluded, LiftsExcluded, LiftsUnknown}[flagsC&3],
		}
		if present&1 != 0 {
			ci.File.DistanceM = new(fval(m.u8()))
		}
		if present&2 != 0 {
			ci.File.ElevationGainM = new(fval(m.u8()))
		}
		if present&4 != 0 {
			ci.File.ElevationLossM = new(fval(m.u8()))
		}
		if present&8 != 0 {
			ci.File.MovingTimeS = new(fval(m.u8()))
		}
		if present&0x10 != 0 {
			ci.ElapsedS = new(fval(m.u8()))
		}
		if flagsC&4 != 0 {
			ci.DeviceID = "dev-" + strconv.Itoa(int(flagsC>>3))
		}
		span := time.Duration(max(len(in.Points), 1)) * 10 * time.Second
		for k := range int(present>>5) & 3 {
			cov, dm := m.u8(), m.u8()
			s := Sibling{
				ActivityID:   "sib-" + strconv.Itoa(k),
				GPSDistanceM: float64(dm) * 30,
				GPSBridgedM:  float64(m.u8()) * 3,
				GPSQuality:   []Tier{TierGood, TierFair, TierPoor, "other"}[cov&3],
				GPSCoverage:  float64(cov) / 255,
				Recording:    RecordingFingerprint{DeviceID: "sib-dev", Timestamps: slices.Clone(Fingerprint(in, "").Timestamps)},
				Span:         TimeRange{Start: genT0, End: genT0.Add(span * time.Duration(1+cov%3) / 2)},
			}
			if cov&4 != 0 {
				s.Recording.Timestamps = nil
			}
			ci.Siblings = append(ci.Siblings, s)
		}

		res := Check(ci)
		requireUnchanged(t, in, snap)
		requireCheckResult(t, ci, res, fin)

		// The stream loader and the file values pass the database boundary
		// (FinitePoint, FileValues.Finite); after it, hostile input gives a
		// finite, JSON-serialisable result. The elapsed time is an integer
		// column and therefore always finite.
		if !fin {
			sane := ci
			sane.Points = slices.Clone(in.Points)
			for i := range sane.Points {
				FinitePoint(&sane.Points[i])
			}
			sane.File = ci.File.Finite()
			if sane.ElapsedS != nil && !allFinite(*sane.ElapsedS) {
				sane.ElapsedS = nil
			}
			requireCheckResult(t, sane, Check(sane), true)
		}
	})
}

// requireCheckResult asserts the invariants of a Check result; fin marks an
// input whose unguarded numeric fields are all finite.
func requireCheckResult(t *testing.T, ci CheckInput, res Result, fin bool) {
	t.Helper()
	if res.AlgorithmVersion != AlgorithmVersion || res.GPS == nil || res.Speeds == nil {
		t.Fatalf("Check: missing fixed parts: %+v", res)
	}
	raw, err := json.Marshal(res)
	if fin {
		if err != nil {
			t.Fatalf("Check result is not JSON-serialisable: %v", err)
		}
		raw2, err := json.Marshal(Check(ci))
		if err != nil || string(raw) != string(raw2) {
			t.Fatalf("Check is not deterministic")
		}
		var back Result
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatalf("Check result does not round-trip: %v", err)
		}
	}

	for _, mr := range []MetricResult{res.Distance, res.Elevation, res.MovingTime} {
		checkMetricResult(t, mr, fin)
	}
	if res.Altitude != nil && fin && !allFinite(res.Altitude.MaxRiseM, res.Altitude.MaxDropM, res.Altitude.LooseGainM, res.Altitude.LooseLossM, res.Altitude.GainBoundM, res.Altitude.LossBoundM) {
		t.Fatalf("Check: non-finite altitude summary: %+v", res.Altitude)
	}
	if fin {
		g := res.GPS
		if !allFinite(g.Coverage, g.RejectedShare, g.StationaryShare, g.LargestGapS, g.TotalM, g.LowerBoundM, g.LiftDistanceM, g.BridgedM) ||
			g.Coverage < 0 || g.Coverage > 1 || g.RejectedShare < 0 || g.RejectedShare > 1 || g.TotalM < 0 || g.BridgedM < 0 || g.LiftDistanceM < 0 {
			t.Fatalf("Check: GPS summary out of range: %+v", g)
		}
		sp := res.Speeds
		if !allFinite(sp.GPSCumMaxM, sp.DeviceCumMaxM) || sp.GPSCumMaxM < 0 || sp.DeviceCumMaxM < 0 ||
			sp.GPSMaxMS != nil && (!allFinite(*sp.GPSMaxMS) || *sp.GPSMaxMS < 0) ||
			sp.DeviceMaxMS != nil && (!allFinite(*sp.DeviceMaxMS) || *sp.DeviceMaxMS < 0) {
			t.Fatalf("Check: speed summary out of range: %+v", sp)
		}
		if mx := sp.MaxSpeedMS(SourceGroup, 1000); mx != nil && (!allFinite(*mx) || *mx < 0) {
			t.Fatalf("MaxSpeedMS(group) = %v", *mx)
		}
	}
}

func checkMetricResult(t *testing.T, mr MetricResult, finite bool) {
	t.Helper()
	switch mr.Verdict {
	case VerdictImpossible, VerdictImpossibleUnverified, VerdictNotable, VerdictPlausible, VerdictUnknown:
	default:
		t.Fatalf("%s: unknown verdict %q", mr.Metric, mr.Verdict)
	}
	hasFile := mr.FileValue != nil || mr.FileLossValue != nil
	if mr.Eligibility.Status == EligibilityUnknown {
		if len(mr.Candidates) != 0 || mr.Replacement != "" || mr.Verdict != VerdictUnknown || len(mr.Rules) != 0 {
			t.Fatalf("%s: unchecked metric carries a result: %+v", mr.Metric, mr)
		}
	}
	if !hasFile && mr.Verdict != VerdictUnknown {
		t.Fatalf("%s: verdict %q without a file value", mr.Metric, mr.Verdict)
	}
	if mr.Verdict == VerdictImpossible && (mr.Eligibility.Status != EligibilityChecked || mr.Replacement == "") {
		t.Fatalf("%s: impossible without a checked metric and a good replacement: %+v", mr.Metric, mr)
	}
	if (mr.Verdict == VerdictUnknown || mr.Verdict == VerdictPlausible) && (mr.ReasonCode != "" || len(mr.Rules) != 0) {
		t.Fatalf("%s: %q verdict carries a reason: %+v", mr.Metric, mr.Verdict, mr)
	}
	if (mr.Verdict == VerdictImpossible || mr.Verdict == VerdictImpossibleUnverified || mr.Verdict == VerdictNotable) && (len(mr.Rules) == 0 || mr.ReasonCode != mr.Rules[0].Rule) {
		t.Fatalf("%s: verdict %q without its leading rule: %+v", mr.Metric, mr.Verdict, mr)
	}
	if mr.Replacement != "" {
		ok := false
		for _, c := range mr.Candidates {
			if c.Source == mr.Replacement && c.Quality.Tier == TierGood {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("%s: replacement %q is not a good candidate: %+v", mr.Metric, mr.Replacement, mr.Candidates)
		}
	}
	if src, id, ok := SuggestedSource(mr); ok {
		found := false
		for _, c := range mr.Candidates {
			if c.Source == src && (src != SourceGroup || c.SourceActivityID == id) {
				found = true
			}
		}
		if !found || src == SourceDEM || src == SourceFile {
			t.Fatalf("%s: suggested %q/%q is not an offered candidate: %+v", mr.Metric, src, id, mr.Candidates)
		}
	}
	if !finite {
		return
	}
	for _, c := range mr.Candidates {
		if !allFinite(c.Value) || c.Value < 0 || c.LossValue != nil && (!allFinite(*c.LossValue) || *c.LossValue < 0) {
			t.Fatalf("%s: candidate value out of range: %+v", mr.Metric, c)
		}
	}
	for k, v := range mr.ReasonParams {
		if !allFinite(v) {
			t.Fatalf("%s: reason parameter %s = %v", mr.Metric, k, v)
		}
	}
}
