package database

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestStreamScanDestsMatchColumns checks that both scan lists have one
// destination per column of streamPointColumnsSQL and that the list of an API
// stream row points into that row.
func TestStreamScanDestsMatchColumns(t *testing.T) {
	columns := len(strings.Split(streamPointColumnsSQL, ","))

	var point model.StreamPoint
	pointDest := streamPointScanDest(&point)
	if len(pointDest) != columns {
		t.Fatalf("streamPointScanDest has %d destinations, column list has %d", len(pointDest), columns)
	}

	var response model.StreamResponse
	responseDest := streamResponseScanDest(&response)
	if len(responseDest) != columns {
		t.Fatalf("streamResponseScanDest has %d destinations, column list has %d", len(responseDest), columns)
	}
	if responseDest[0] != any(&response.Time) {
		t.Error("first destination is not the Time field of the response row")
	}
	if responseDest[1] != any(&response.Lat) {
		t.Error("second destination is not the Lat field of the response row")
	}
	if last := responseDest[columns-1]; last != any(&response.GlucoseMgDl) {
		t.Error("last destination is not the GlucoseMgDl field of the response row")
	}

	// Writing through a destination must reach the response row itself.
	hr, ok := responseDest[6].(**int16)
	if !ok {
		t.Fatalf("destination 6 has type %T, want **int16", responseDest[6])
	}
	v := int16(123)
	*hr = &v
	if response.HeartRate == nil || *response.HeartRate != 123 {
		t.Error("a value written through the heart rate destination did not reach the response row")
	}
}
