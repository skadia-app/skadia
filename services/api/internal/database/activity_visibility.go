package database

// visibleActivityFilter counts each recording once: it drops the secondaries of
// a recording group, the hidden sources of a fusion, and the legs of either.
// The rule itself is the view skadia_activity_recordings, which the ML
// service reads as well. See CountedActivitySQL for IS NOT DISTINCT FROM.
const visibleActivityFilter = `EXISTS (
        SELECT 1 FROM skadia_activity_recordings recording
        WHERE recording.activity_id = a.id AND recording.user_id IS NOT DISTINCT FROM a.user_id
          AND NOT recording.is_secondary
    )`

// VisibleActivitySQL returns the condition that selects visible recordings, for
// lists, searches and selections: merged and grouped recordings appear once, and
// activities left out of the statistics are included. Sums and rankings use
// CountedActivitySQL. The activity list and best efforts have their own rule,
// which also leaves out a source chosen as the primary of its group. The
// activity row must be aliased as a.
func VisibleActivitySQL() string {
	return visibleActivityFilter
}
