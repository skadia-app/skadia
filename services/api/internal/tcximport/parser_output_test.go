package tcximport

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestParseTCXCompleteOutput(t *testing.T) {
	const input = `<TrainingCenterDatabase><Activities><Activity Sport="Running">
 <Id>2026-01-01T00:00:00Z</Id><Creator><Name>synthetic</Name></Creator>
 <Lap StartTime="2026-01-01T00:00:00Z">
  <TotalTimeSeconds>10</TotalTimeSeconds><DistanceMeters>20</DistanceMeters><MaximumSpeed>3</MaximumSpeed><Calories>7</Calories>
  <AverageHeartRateBpm><Value>120</Value></AverageHeartRateBpm><MaximumHeartRateBpm><Value>150</Value></MaximumHeartRateBpm><Cadence>70</Cadence>
  <Extensions><LX><AvgWatts>200</AvgWatts><MaxWatts>300</MaxWatts><MaxBikeCadence>90</MaxBikeCadence></LX></Extensions>
  <Track>
   <Trackpoint><Time>2026-01-01T00:00:00Z</Time><DistanceMeters>0</DistanceMeters><AltitudeMeters>100</AltitudeMeters><HeartRateBpm><Value>120</Value></HeartRateBpm><Extensions><TPX><Watts>100</Watts><Speed>4</Speed></TPX></Extensions></Trackpoint>
   <Trackpoint><Time>2026-01-01T00:00:05Z</Time><DistanceMeters>10</DistanceMeters><AltitudeMeters>100</AltitudeMeters><HeartRateBpm><Value>130</Value></HeartRateBpm><Extensions><TPX><Watts>150</Watts><Speed>3</Speed></TPX></Extensions></Trackpoint>
   <Trackpoint><Time>2026-01-01T00:00:10Z</Time><DistanceMeters>20</DistanceMeters><AltitudeMeters>100</AltitudeMeters><HeartRateBpm><Value>140</Value></HeartRateBpm><Extensions><TPX><Speed>0.2</Speed></TPX></Extensions></Trackpoint>
  </Track>
 </Lap>
 <Lap StartTime="2026-01-01T00:00:30Z">
  <TotalTimeSeconds>10</TotalTimeSeconds><DistanceMeters>30</DistanceMeters>
  <AverageHeartRateBpm><Value>100</Value></AverageHeartRateBpm><MaximumHeartRateBpm><Value>110</Value></MaximumHeartRateBpm>
 </Lap></Activity></Activities></TrainingCenterDatabase>`
	got, err := ParseTCX(strings.NewReader(input), "synthetic.tcx")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for i := range got.Laps {
		id := got.Laps[i].ID
		if _, err := uuid.Parse(id); err != nil || ids[id] {
			t.Fatalf("invalid or repeated lap ID %q", id)
		}
		ids[id] = true
		got.Laps[i].ID = fmt.Sprintf("lap-%d", i)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	want := &model.ActivityData{
		FileFormat: "tcx", OriginalName: "synthetic.tcx", Source: "synthetic", SportType: "running",
		StartedAt: start, EndedAt: at(40), ElapsedTimeS: 40, TimerTimeS: new(20), DeviceMovingTimeS: 20, MovingTimeS: 15,
		TotalsOrigins: model.TotalsOrigins{Distance: model.OriginParserDerived, Elevation: model.OriginParserDerived, MovingTime: model.OriginStreamMin},
		DistanceM:     50, MinElevationM: 100, MaxElevationM: 100, AvgSpeedMS: 2.5, MaxSpeedMS: 4, AvgHeartRate: 110, MaxHeartRate: 150,
		Streams: []model.StreamPoint{
			{Time: at(0), DistanceM: new(0.0), AltitudeM: new(100.0), HeartRate: new(int16(120)), PowerW: new(int16(100)), SpeedMS: new(4.0)},
			{Time: at(5), DistanceM: new(10.0), AltitudeM: new(100.0), HeartRate: new(int16(130)), PowerW: new(int16(150)), SpeedMS: new(3.0)},
			{Time: at(10), DistanceM: new(20.0), AltitudeM: new(100.0), HeartRate: new(int16(140)), SpeedMS: new(0.2)},
		},
		Laps: []model.LapRecord{
			{ID: "lap-0", StartTime: start, EndTime: at(10), TotalElapsedTimeS: 10, TotalTimerTimeS: 10, HasTimer: true, TotalDistanceM: 20, TotalCalories: 7, AvgHeartRate: 120, MaxHeartRate: 150, AvgCadence: 70, MaxCadence: 90, AvgPowerW: 200, MaxPowerW: 300, MaxSpeedMS: 3},
			{ID: "lap-1", MessageIndex: 1, StartTime: at(30), EndTime: at(40), TotalElapsedTimeS: 10, TotalTimerTimeS: 10, HasTimer: true, TotalDistanceM: 30, AvgHeartRate: 100, MaxHeartRate: 110},
		},
		Events: []model.EventRecord{{Timestamp: start}, {Timestamp: at(10), EventType: 4}, {Timestamp: at(30)}, {Timestamp: at(40), EventType: 4}},
	}
	actual, expected := reflect.ValueOf(*got), reflect.ValueOf(*want)
	for i := range actual.NumField() {
		gotField, wantField := actual.Field(i).Interface(), expected.Field(i).Interface()
		if !reflect.DeepEqual(gotField, wantField) {
			t.Errorf("%s: got %+v, want %+v", actual.Type().Field(i).Name, gotField, wantField)
		}
	}
}

func TestParseTCXErrorOrder(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"empty", "<TrainingCenterDatabase/>", "no activities found in TCX file"},
		{"lap before track", "<Lap><DistanceMeters>-1</DistanceMeters><Track><Trackpoint><Time>invalid</Time><DistanceMeters>-2</DistanceMeters></Trackpoint></Track></Lap>", "invalid TCX lap distance"},
		{"distance before clock", "<Lap><Track><Trackpoint><Time>invalid</Time><DistanceMeters>-2</DistanceMeters></Trackpoint></Track></Lap>", "invalid TCX trackpoint distance"},
		{"after distance resets", "<Lap><Track><Trackpoint><Time>2026-01-01T00:00:00Z</Time><DistanceMeters>600000000</DistanceMeters></Trackpoint><Trackpoint><Time>2026-01-01T00:00:01Z</Time><DistanceMeters>0</DistanceMeters></Trackpoint><Trackpoint><Time>2026-01-01T00:00:02Z</Time><DistanceMeters>500000000</DistanceMeters></Trackpoint></Track></Lap>", "invalid TCX cumulative distance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := tc.input
			if strings.HasPrefix(input, "<Lap>") {
				input = "<TrainingCenterDatabase><Activities><Activity>" + input + "</Activity></Activities></TrainingCenterDatabase>"
			}
			got, err := ParseTCX(strings.NewReader(input), "synthetic.tcx")
			if got != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("data=%v error=%v, want nil and %q", got, err, tc.want)
			}
		})
	}
}
