package fitimport

import (
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestApplyUserProfileAndZones_FTPBelongsToSport(t *testing.T) {
	for sport, want := range map[string][2]int{"cycling": {260, 0}, "running": {0, 260}, "hiking": {0, 0}, "e_biking": {260, 0}} {
		data := &model.ActivityData{SportType: sport}
		zones := mesgdef.NewZonesTarget(nil)
		zones.FunctionalThresholdPower = 260
		applyUserProfileAndZones(data, nil, zones)
		if got := [2]int{data.RecordingProfile.FTP, data.RecordingProfile.RunningFTP}; got != want {
			t.Errorf("%s: profile and running FTP %v, want %v", sport, got, want)
		}
	}
}

func TestRecordingProfileMaximum(t *testing.T) {
	for _, pair := range [][2]uint8{{182, 170}, {165, 182}, {182, 255}, {255, 182}} {
		data := &model.ActivityData{}
		profile, zones := mesgdef.NewUserProfile(nil), mesgdef.NewZonesTarget(nil)
		profile.DefaultMaxHeartRate, zones.MaxHeartRate = pair[0], pair[1]
		applyUserProfileAndZones(data, profile, zones)
		if got := data.RecordingProfile.MaxHR; got != 182 {
			t.Errorf("maximum from %v = %d, want 182", pair, got)
		}
	}
}

func TestRecordingProfileMultisportPower(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name          string
		first, second typedef.Sport
		targets       []uint16
		want          [2][2]int
	}{
		{"bike and run", typedef.SportCycling, typedef.SportRunning, []uint16{260}, [2][2]int{}},
		{"two targets", typedef.SportRunning, typedef.SportCycling, []uint16{290, 260}, [2][2]int{}},
		{"swim and bike", typedef.SportSwimming, typedef.SportCycling, []uint16{260}, [2][2]int{{}, {260, 0}}},
		{"run and swim", typedef.SportRunning, typedef.SportSwimming, []uint16{290}, [2][2]int{{0, 290}, {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var messages []proto.Message
			for _, watts := range tc.targets {
				target := mesgdef.NewZonesTarget(nil)
				target.FunctionalThresholdPower, target.ThresholdHeartRate = watts, 165
				messages = append(messages, target.ToMesg(nil))
			}
			raw := encodeWindowTestMessages(t, messages, windowTestRecords(0, 2*minute, time.Second), []proto.Message{
				windowTestSessionMesg(tc.first, 0, minute, minute, minute),
				windowTestSessionMesg(tc.second, minute, 2*minute, minute, minute),
			})
			legs, err := ParseMultiSessionFIT(raw, "race.fit")
			if err != nil || len(legs) != 2 {
				t.Fatalf("got %d legs, error %v", len(legs), err)
			}
			for i, leg := range legs {
				p := leg.RecordingProfile
				if p == nil || p.LTHR != 165 || [2]int{p.FTP, p.RunningFTP} != tc.want[i] {
					t.Errorf("leg %d profile %+v, want FTPs %v and threshold 165", i, p, tc.want[i])
				}
			}
		})
	}
}
