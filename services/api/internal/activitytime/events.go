package activitytime

import (
	"cmp"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Transitions returns the device timer changes without modifying the
// source event feed. At a shared boundary the old session stops before the
// next starts, independent of file or database row order.
func Transitions(events []model.EventRecord) []model.EventRecord {
	var result []model.EventRecord
	for _, event := range events {
		if event.Event != 0 || event.Timestamp.IsZero() {
			continue
		}
		switch event.EventType {
		case 0, 1, 4, 8, 9: // start, stop, stop_all, stop_disable, stop_disable_all
			result = append(result, event)
		}
	}
	slices.SortFunc(result, func(a, b model.EventRecord) int {
		if d := a.Timestamp.Compare(b.Timestamp); d != 0 {
			return d
		}
		return cmp.Compare(b.EventType, a.EventType)
	})
	return slices.CompactFunc(result, func(a, b model.EventRecord) bool {
		return a.Timestamp.Equal(b.Timestamp) && a.EventType == b.EventType
	})
}
