package workshop

import (
	"time"
)

// indexActive joins the consecutive active statuses of each gear. Usage and
// rotation still use the original uninterrupted mount spans.
func (l Lifecycle) indexActive() {
	for target, changes := range l.statuses {
		if target.Kind != GearTarget {
			continue
		}
		var spans []Window
		for i, c := range changes {
			if c.State != StatusActive {
				continue
			}
			var end time.Time
			if i+1 < len(changes) {
				end = changes[i+1].At
				if end.Equal(c.At) {
					continue
				}
			}
			if len(spans) > 0 && spans[len(spans)-1].End.Equal(c.At) {
				spans[len(spans)-1].End = end
				continue
			}
			spans = append(spans, Window{Start: c.At, End: end})
		}
		l.active[target.ID] = spans
	}
}
