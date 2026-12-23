package database

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type workshopTypeKey struct{ kind, key string }

// Resolve localized labels and inherited synonyms once per type, before
// counting or paging matches. The selected display language does not narrow
// search when the recorded name or the label uses another language.
func (x *workshopSelection) indexTypeMatches(search string) {
	if search == "" {
		return
	}
	x.typeMatches = map[workshopTypeKey]bool{}
	matches := func(labels map[string]string) bool {
		for _, label := range labels {
			if strings.Contains(strings.ToLower(label), search) {
				return true
			}
		}
		return false
	}
	for _, t := range x.catalog.GearTypes {
		if matches(t.Labels) || strings.Contains(strings.ToLower(t.LabelDE), search) {
			x.typeMatches[workshopTypeKey{workshop.GearTarget, t.Key}] = true
		}
	}
	registry := x.catalog.WorkshopCatalog()
	for _, t := range x.catalog.ComponentTypes {
		if matches(t.Labels) || strings.Contains(strings.ToLower(t.LabelDE), search) {
			x.typeMatches[workshopTypeKey{workshop.PartTarget, t.Key}] = true
			continue
		}
		defaults, _ := registry.Part(t.Key)
		for _, synonym := range defaults.Synonyms {
			if matches(synonym) {
				x.typeMatches[workshopTypeKey{workshop.PartTarget, t.Key}] = true
				break
			}
		}
	}
}
