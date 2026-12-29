package database

import (
	"math"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestFileTotalsFiniteCopy(t *testing.T) {
	f := FileTotals{
		DistanceM: new(100.0), ElevationGainM: new(math.NaN()), ElevationLossM: new(math.Inf(1)),
		MovingTimeS: new(0.0), AvgSpeedMS: new(math.Inf(-1)),
		Origins: model.TotalsOrigins{Distance: model.OriginEdited}, Only: []valuecheck.Metric{valuecheck.MetricDistance},
	}
	got := f.finite()
	want := &FileTotals{
		DistanceM: new(100.0), MovingTimeS: new(0.0),
		Origins: f.Origins, Only: f.Only,
	}
	if got == &f || !reflect.DeepEqual(got, want) {
		t.Fatalf("finite copy = %+v, want %+v in a new struct", got, want)
	}
	if got.DistanceM != f.DistanceM || got.MovingTimeS != f.MovingTimeS {
		t.Fatal("finite copy lost the original finite pointers")
	}
	if !math.IsNaN(*f.ElevationGainM) || !math.IsInf(*f.ElevationLossM, 1) || !math.IsInf(*f.AvgSpeedMS, -1) {
		t.Fatal("finite changed its input")
	}
}

func TestFileTotalsSetWindowDistance(t *testing.T) {
	for _, tc := range []struct {
		name               string
		distance, avg, max float64
		wantAvg, wantMax   *float64
	}{
		{"stationary", 0, 0, 0, new(0.0), new(0.0)},
		{"moving without speeds", 120, 0, 0, nil, nil},
		{"moving with speeds", 120, 2, 4, new(2.0), new(4.0)},
		{"moving with maximum only", 120, 0, 4, nil, new(4.0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := FileTotals{Origins: model.TotalsOrigins{Elevation: model.OriginPlatform}}
			f.SetWindowDistance(tc.distance, tc.avg, tc.max)
			want := FileTotals{
				DistanceM: new(tc.distance), AvgSpeedMS: tc.wantAvg, MaxSpeedMS: tc.wantMax,
				Origins: model.TotalsOrigins{Distance: model.OriginEdited, Elevation: model.OriginPlatform},
			}
			if !reflect.DeepEqual(f, want) {
				t.Fatalf("window totals = %+v, want %+v", f, want)
			}
		})
	}
}

func TestTotalsFileMerge(t *testing.T) {
	defaults := model.TotalsOrigins{
		Distance: model.OriginDeviceSession, Elevation: model.OriginParserDerived, MovingTime: model.OriginPlatform,
	}
	base := totalsFile{
		Distance:   fileMetric{Value: new(100.0), Origin: model.OriginDeviceSession},
		Elevation:  fileMetric{Value: new(20.0), Loss: new(10.0), Origin: model.OriginDeviceSession},
		MovingTime: fileMetric{Value: new(50.0), Origin: model.OriginDeviceSession},
		AvgSpeedMS: new(2.0), MaxSpeedMS: new(4.0), MovingTimeIsElapsedFallback: true,
	}
	for _, tc := range []struct {
		name        string
		before      totalsFile
		incoming    *FileTotals
		fillMissing bool
		want        totalsFile
	}{
		{name: "nil input keeps values", before: base, want: base},
		{
			name: "replace all values and default origins", before: base,
			incoming: &FileTotals{DistanceM: new(200.0), ElevationGainM: new(30.0), ElevationLossM: new(15.0), MovingTimeS: new(80.0), AvgSpeedMS: new(2.5), MaxSpeedMS: new(5.0)},
			want: totalsFile{
				Distance:   fileMetric{Value: new(200.0), Origin: model.OriginDeviceSession, Changed: true},
				Elevation:  fileMetric{Value: new(30.0), Loss: new(15.0), Origin: model.OriginParserDerived, Changed: true},
				MovingTime: fileMetric{Value: new(80.0), Origin: model.OriginPlatform, Changed: true},
				AvgSpeedMS: new(2.5), MaxSpeedMS: new(5.0),
			},
		},
		{
			name: "distance only also replaces speeds", before: base,
			incoming: &FileTotals{DistanceM: new(200.0), MaxSpeedMS: new(6.0), Only: []valuecheck.Metric{valuecheck.MetricDistance}, Origins: model.TotalsOrigins{Distance: model.OriginEdited}},
			want: totalsFile{
				Distance:  fileMetric{Value: new(200.0), Origin: model.OriginEdited, Changed: true},
				Elevation: base.Elevation, MovingTime: base.MovingTime, MaxSpeedMS: new(6.0), MovingTimeIsElapsedFallback: true,
			},
		},
		{
			name: "fill keeps existing values and elapsed flag", before: base, fillMissing: true,
			incoming: &FileTotals{DistanceM: new(200.0), ElevationGainM: new(30.0), ElevationLossM: new(15.0), MovingTimeS: new(80.0), AvgSpeedMS: new(2.5), MaxSpeedMS: new(5.0)},
			want:     base,
		},
		{
			name: "fill zero and absent values", fillMissing: true,
			before:   totalsFile{Distance: fileMetric{Value: new(0.0)}, AvgSpeedMS: new(0.0), MovingTime: fileMetric{Value: new(0.0)}},
			incoming: &FileTotals{DistanceM: new(100.0), ElevationLossM: new(8.0), MovingTimeS: new(50.0), AvgSpeedMS: new(2.0), MaxSpeedMS: new(4.0), Origins: model.TotalsOrigins{MovingTimeIsElapsedFallback: true}},
			want: totalsFile{
				Distance:   fileMetric{Value: new(100.0), Origin: model.OriginDeviceSession, Changed: true},
				Elevation:  fileMetric{Loss: new(8.0), Origin: model.OriginParserDerived, Changed: true},
				MovingTime: fileMetric{Value: new(50.0), Origin: model.OriginPlatform, Changed: true},
				AvgSpeedMS: new(2.0), MaxSpeedMS: new(4.0), MovingTimeIsElapsedFallback: true,
			},
		},
		{
			name: "fill missing loss preserves known gain origin", fillMissing: true,
			before:   totalsFile{Elevation: fileMetric{Value: new(20.0), Origin: model.OriginEdited}},
			incoming: &FileTotals{ElevationGainM: new(30.0), ElevationLossM: new(8.0), Only: []valuecheck.Metric{valuecheck.MetricElevation}},
			want:     totalsFile{Elevation: fileMetric{Value: new(20.0), Loss: new(8.0), Origin: model.OriginEdited, Changed: true}},
		},
		{
			name: "fill keeps a zero speed when incoming speed is absent", fillMissing: true,
			before:   totalsFile{Distance: base.Distance, AvgSpeedMS: new(0.0)},
			incoming: &FileTotals{MaxSpeedMS: new(4.0), Only: []valuecheck.Metric{valuecheck.MetricDistance}},
			want:     totalsFile{Distance: base.Distance, AvgSpeedMS: new(0.0), MaxSpeedMS: new(4.0)},
		},
		{
			name: "fill missing moving time also replaces elapsed flag", fillMissing: true,
			before:   totalsFile{MovingTime: fileMetric{Value: new(0.0)}, MovingTimeIsElapsedFallback: true},
			incoming: &FileTotals{MovingTimeS: new(50.0), Only: []valuecheck.Metric{valuecheck.MetricMovingTime}},
			want:     totalsFile{MovingTime: fileMetric{Value: new(50.0), Origin: model.OriginPlatform, Changed: true}},
		},
		{
			name: "replace missing moving time clears elapsed flag", before: base,
			incoming: &FileTotals{Only: []valuecheck.Metric{valuecheck.MetricMovingTime}, Origins: model.TotalsOrigins{MovingTimeIsElapsedFallback: true}},
			want:     totalsFile{Distance: base.Distance, Elevation: base.Elevation, MovingTime: fileMetric{Origin: model.OriginPlatform, Changed: true}, AvgSpeedMS: base.AvgSpeedMS, MaxSpeedMS: base.MaxSpeedMS},
		},
		{
			name: "fill missing without incoming value keeps elapsed flag", fillMissing: true,
			before:   totalsFile{MovingTimeIsElapsedFallback: true},
			incoming: &FileTotals{Only: []valuecheck.Metric{valuecheck.MetricMovingTime}},
			want:     totalsFile{MovingTimeIsElapsedFallback: true},
		},
		{
			name: "equal replacement resets changed flag", before: totalsFile{Distance: fileMetric{Value: new(100.0), Origin: model.OriginDeviceSession, Changed: true}},
			incoming: &FileTotals{DistanceM: new(100.0), Only: []valuecheck.Metric{valuecheck.MetricDistance}},
			want:     totalsFile{Distance: fileMetric{Value: new(100.0), Origin: model.OriginDeviceSession}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := tc.before
			file.mergeFile(tc.incoming, tc.fillMissing, defaults)
			if !reflect.DeepEqual(file, tc.want) {
				t.Fatalf("merged file = %+v, want %+v", file, tc.want)
			}
		})
	}
}

func TestTotalsFileCheck(t *testing.T) {
	for _, tc := range []struct {
		name              string
		origin            model.TotalsOrigin
		fallback, derived bool
	}{
		{"device time", model.OriginDeviceSession, false, false},
		{"derived time", model.OriginParserDerived, false, true},
		{"platform time", model.OriginPlatform, false, true},
		{"elapsed fallback", model.OriginPlatform, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := totalsFile{
				Distance:                    fileMetric{Value: new(100.0)},
				Elevation:                   fileMetric{Value: new(20.0), Loss: new(15.0), Origin: model.OriginPlatform},
				MovingTime:                  fileMetric{Value: new(50.0), Origin: tc.origin},
				MovingTimeIsElapsedFallback: tc.fallback,
			}
			want := valuecheck.FileValues{DistanceM: new(100.0), ElevationGainM: new(20.0), ElevationLossM: new(15.0), MovingTimeS: new(50.0), MovingTimeDerived: tc.derived, ElevationPlatform: true}
			if tc.fallback {
				want.MovingTimeS = nil
			}
			if got := file.checkFile(); !reflect.DeepEqual(got, want) {
				t.Fatalf("check file = %+v, want %+v", got, want)
			}
		})
	}
}
