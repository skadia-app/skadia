package model

// Defaults and ranges of the duplicate search settings.
const (
	DefaultGPSDuplicateThreshold = 75
	minGPSDuplicateThreshold     = 60
	maxGPSDuplicateThreshold     = 95

	DefaultFusionTimeWindowMin = 30
	minFusionTimeWindowMin     = 1
	maxFusionTimeWindowMin     = 120
)

// ImportSettings steuert das Duplikat-Handling beim Import.
type ImportSettings struct {
	ConflictStrategy      string `json:"conflict_strategy"`       // "enrich_missing"|"replace_all"|"skip"
	GPSDuplicateThreshold int    `json:"gps_duplicate_threshold"` // 60–95, Default 75
	FusionTimeWindowMin   int    `json:"fusion_time_window_min"`  // 1–120 Minuten, Default 30
}

// Normalize replaces each value that is not allowed by its default. It applies
// to values from a request as well as to stored ones, so a search never uses a
// value the settings page cannot show.
func (s *ImportSettings) Normalize() {
	switch s.ConflictStrategy {
	case "enrich_missing", "replace_all", "skip":
	default:
		s.ConflictStrategy = "enrich_missing"
	}
	if s.GPSDuplicateThreshold < minGPSDuplicateThreshold || s.GPSDuplicateThreshold > maxGPSDuplicateThreshold {
		s.GPSDuplicateThreshold = DefaultGPSDuplicateThreshold
	}
	if s.FusionTimeWindowMin < minFusionTimeWindowMin || s.FusionTimeWindowMin > maxFusionTimeWindowMin {
		s.FusionTimeWindowMin = DefaultFusionTimeWindowMin
	}
}
