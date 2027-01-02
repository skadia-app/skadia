package graph

import "testing"

func TestParseMtbScale(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"0": "S0", "3": "S3", "5": "S5", "6": "S6", "S2": "S2",
		"0+": "S0", "1-": "S1", "3+": "S3", "3-": "S3", " 2 + ": "S2",
		"1.5": "S2", "1,5": "S2", "0.3": "S1",
		"1-2": "S2", "2;1": "S2", "2/3": "S3", "1,3": "S3", "2+;3-": "S3", "1+-2": "S2",
		"0,5;3,5": "S4", "1,3,5": "S5", "1,5-2,5": "S3", "1,5/2": "S2",
		"6;unknown": "S6", "2;yes": "S2", "1-7": "S1", "-1;2": "S2",
		"": "", "7": "", "-1": "", "NaN": "", "1e9": "", "yes": "", "+": "", ";": "",
	} {
		v := ParseMtbScale(in)
		if got := MtbScaleShort(v); got != want {
			t.Errorf("ParseMtbScale(%q) = %q, want %q", in, got, want)
		}
		if got := DecodeMtbScale(EncodeOSMTags(&RawTags{MtbScale: in})); got != v {
			t.Errorf("tile grade of %q = %d, want %d", in, got, v)
		}
		if got := DecodeMtbScaleUphill(EncodeEdgeTags2(&RawTags{MtbScaleUphill: in}, &RawEnrichment{})); got != v {
			t.Errorf("tile uphill grade of %q = %d, want %d", in, got, v)
		}
	}
}
