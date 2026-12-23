package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestApplyUserProfileAndZones_FTPBelongsToSport(t *testing.T) {
	for sport, want := range map[string][2]int{"cycling": {260, 0}, "running": {0, 260}, "hiking": {0, 0}, "e_biking": {260, 0}} {
		data := &model.ActivityData{SportType: sport}
		zones := mesgdef.NewZonesTarget(nil)
		zones.FunctionalThresholdPower = 260
		applyUserProfileAndZones(data, nil, zones)
		if got := [2]int{data.UserProfileImport.FTP, data.UserProfileImport.RunningFTP}; got != want {
			t.Errorf("%s: profile and running FTP %v, want %v", sport, got, want)
		}
	}
}
