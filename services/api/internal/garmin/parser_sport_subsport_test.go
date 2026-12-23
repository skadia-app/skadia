package garmin

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func TestDecodeSport_WithoutSubSport(t *testing.T) {
	for want, subSport := range map[int16]typedef.SubSport{0: typedef.SubSportInvalid, 3: typedef.SubSportTrail} {
		sport := mesgdef.NewSport(nil).SetSport(typedef.SportRunning).SetSubSport(subSport)
		raw, err := encodeSyntheticFIT([]proto.Message{sport.ToMesg(nil)})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := decodeSport(raw); err != nil || got.Sport != 1 || got.SubSport != want {
			t.Errorf("sub-sport %d: got %+v, error %v, want %d", subSport, got, err, want)
		}
	}
}
