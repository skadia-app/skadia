package sport_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// The model package imports sport, so this parity check lives in an external
// test package.
func TestGeneratedSportLabelsCoverEverySupportedLocale(t *testing.T) {
	for _, locale := range model.SupportedUserLocales {
		for _, def := range sport.GeneratedSportDefsForTest() {
			key := def.SportType
			if def.Labels[locale] == "" {
				t.Errorf("sport %q lacks label for locale %q", key, locale)
			}
			if def.AutoTitles[locale] == "" {
				t.Errorf("sport %q lacks auto title for locale %q", key, locale)
			}
			for _, subKey := range def.SubTypeOrder {
				st := def.SubTypes[subKey]
				if st.Labels[locale] == "" {
					t.Errorf("sport %q sub-type %q lacks label for locale %q", key, subKey, locale)
				}
			}
		}
	}
}
