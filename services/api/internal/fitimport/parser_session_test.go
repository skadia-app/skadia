package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWorkoutFeelValidity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		feel  uint8
		want  int
		valid bool
	}{
		{"absent", basetype.Uint8Invalid, 0, false},
		{"valid zero", 0, 0, true},
		{"valid nonzero", 80, 80, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := mesgdef.NewSession(nil)
			session.WorkoutFeel = tc.feel
			var data model.ActivityData
			applySessionSummary(&data, session)
			if data.WorkoutFeel != tc.want || data.WorkoutFeelValid != tc.valid {
				t.Errorf("feel = %d, valid %v; want %d, %v", data.WorkoutFeel, data.WorkoutFeelValid, tc.want, tc.valid)
			}
		})
	}
}
