package tcximport

import (
	"fmt"
	"strings"
	"testing"
)

func powerTCX(watts ...int) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
<Activities><Activity Sport="Biking"><Id>2021-04-18T09:00:00Z</Id><Lap StartTime="2021-04-18T09:00:00Z"><TotalTimeSeconds>60</TotalTimeSeconds><Track>`)
	for i, w := range watts {
		fmt.Fprintf(&sb, `<Trackpoint><Time>2021-04-18T09:00:%02dZ</Time><Extensions><TPX xmlns="http://www.garmin.com/xmlschemas/ActivityExtension/v2"><Watts>%d</Watts></TPX></Extensions></Trackpoint>`, i, w)
	}
	sb.WriteString(`</Track></Lap></Activity></Activities></TrainingCenterDatabase>`)
	return sb.String()
}

func TestParseTCX_OnlyZerosIsNoPowerMeasurement(t *testing.T) {
	for _, c := range []struct {
		watts []int
		kept  bool
	}{{[]int{0, 0, 0}, false}, {[]int{0, 150, 0}, true}} {
		data, err := ParseTCX(strings.NewReader(powerTCX(c.watts...)), "power.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Streams) != 3 {
			t.Fatalf("got %d points, want 3", len(data.Streams))
		}
		for i, p := range data.Streams {
			if (p.PowerW != nil) != c.kept {
				t.Errorf("watts %v: point %d has power = %v, want %v", c.watts, i, p.PowerW != nil, c.kept)
			}
		}
	}
}

func TestParseTCX_PositivePowerWinsAtSameTime(t *testing.T) {
	for _, watts := range [][]int{{200, 180, 0}, {200, 0, 180}} {
		tcx := strings.Replace(powerTCX(watts...), "09:00:02Z", "09:00:01Z", 1)
		data, err := ParseTCX(strings.NewReader(tcx), "power.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Streams) != 2 || data.Streams[1].PowerW == nil || *data.Streams[1].PowerW != 180 {
			t.Errorf("watts %v: got %d points, want the second at 180 W", watts, len(data.Streams))
		}
	}
}

func TestParseTCX_ImplausiblePowerIsDropped(t *testing.T) {
	data, err := ParseTCX(strings.NewReader(powerTCX(200, -5, 40000, 70000, 0)), "power.tcx")
	if err != nil {
		t.Fatal(err)
	}
	for i, kept := range []bool{true, false, false, false, true} {
		if (data.Streams[i].PowerW != nil) != kept {
			t.Errorf("point %d has power = %v, want %v", i, data.Streams[i].PowerW != nil, kept)
		}
	}
}
