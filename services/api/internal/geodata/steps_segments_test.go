package geodata

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

func TestSegmentModeRequirements(t *testing.T) {
	routeOnly := []Feature{FeatureRoutingBRouter}
	if err := CheckSegmentMode(routeOnly, BRouterModeDownload); err != nil {
		t.Fatalf("download: %v", err)
	}
	err := CheckSegmentMode(routeOnly, BRouterModeBuild)
	fe, ok := errors.AsType[*FeatureError](err)
	if !ok || fe.Code != CodeRequirementMissing || fe.Feature != FeatureRoutingBRouter || fe.Requires != FeatureOSMData {
		t.Fatalf("build: %v", err)
	}
	if err := CheckSegmentMode([]Feature{FeatureOSMData, FeatureRoutingBRouter}, BRouterModeBuild); err != nil {
		t.Fatalf("build with map data: %v", err)
	}
	if err := CheckSegmentMode([]Feature{FeatureElevation}, BRouterModeBuild); err != nil {
		t.Fatalf("without segments: %v", err)
	}
	if got := WithSegmentModeRequirements(routeOnly, BRouterModeBuild); !slices.Equal(got, []Feature{FeatureOSMData, FeatureRoutingBRouter}) {
		t.Fatalf("with build requirements: %v", got)
	}
	if got := WithSegmentModeRequirements(routeOnly, BRouterModeDownload); !slices.Equal(got, routeOnly) {
		t.Fatalf("with download requirements: %v", got)
	}
}

func TestSegmentDownloadVersionRoundTrip(t *testing.T) {
	v := httpfetch.Validator{ETag: `W/"a;b"`, LastModified: "Mon, 07 Dec 2026 10:00:00 GMT"}
	s := segmentDownloadVersion(v)
	if got := storedValidator(&s); got != v {
		t.Fatalf("round trip %+v", got)
	}
	empty := segmentDownloadVersion(httpfetch.Validator{})
	if empty == "" || !storedValidator(&empty).IsZero() {
		t.Fatalf("zero validator version %q", empty)
	}
	build := "0123abcd"
	for _, in := range []*string{nil, &build} {
		if !storedValidator(in).IsZero() {
			t.Fatalf("validator from %v", in)
		}
	}
}
