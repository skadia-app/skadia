package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/basetype"
)

func TestExtractStreams_Cadence(t *testing.T) {
	const none = -1
	for name, c := range map[string]struct {
		recorded []uint8
		want     []int16
	}{
		"coasting stays, an invalid value does not": {[]uint8{85, 0, basetype.Uint8Invalid}, []int16{85, 0, none}},
		"nothing but zeros is no sensor":            {[]uint8{0, 0, 0}, []int16{none, none, none}},
	} {
		records := powerRecords(200, 0, 0)
		for i, v := range c.recorded {
			records[i].Cadence = v
		}
		for i, p := range ExtractStreams(records, nil) {
			got := int16(none)
			if p.Cadence != nil {
				got = *p.Cadence
			}
			if got != c.want[i] {
				t.Errorf("%s: point %d = %d, want %d", name, i, got, c.want[i])
			}
		}
	}
}
