package sidecar

import (
	"encoding/json"
	"time"
)

// ManualActivityFile is the S3-stored source file for manual activities and
// Strava CSV-only imports.
// ManualActivityFile is the JSON source file of manual entries and CSV-import
// activities. Numeric totals are written with omitempty and a zero value
// means "not carried", never a recorded zero: reprocessing leaves the stored
// value of such a field untouched.
type ManualActivityFile struct {
	SchemaVersion  int               `json:"schema_version"`
	SkadiaID       string            `json:"skadia_id,omitempty"`
	FileFormat     string            `json:"file_format"`
	SportType      string            `json:"sport_type"`
	SubType        string            `json:"sub_type,omitempty"`
	Title          string            `json:"title,omitempty"`
	Description    string            `json:"description,omitempty"`
	StartedAt      time.Time         `json:"started_at"`
	ElapsedTimeS   float64           `json:"elapsed_time_s,omitempty"`
	MovingTimeS    float64           `json:"moving_time_s,omitempty"`
	DistanceM      float64           `json:"distance_m,omitempty"`
	ElevationGainM float64           `json:"elevation_gain_m,omitempty"`
	ElevationLossM float64           `json:"elevation_loss_m,omitempty"`
	AvgSpeedMS     float64           `json:"avg_speed_ms,omitempty"`
	MaxSpeedMS     float64           `json:"max_speed_ms,omitempty"`
	MaxElevationM  float64           `json:"max_elevation_m,omitempty"`
	MinElevationM  float64           `json:"min_elevation_m,omitempty"`
	AvgHeartRate   float64           `json:"avg_heart_rate,omitempty"`
	MaxHeartRate   int               `json:"max_heart_rate,omitempty"`
	AvgCadence     float64           `json:"avg_cadence,omitempty"`
	TotalCalories  int               `json:"total_calories,omitempty"`
	AvgTempC       float64           `json:"avg_temperature_c,omitempty"`
	Tags           []string          `json:"tags,omitempty"`
	GearID         string            `json:"gear_id,omitempty"`
	IsElectric     bool              `json:"is_electric,omitempty"`
	IsIndoor       bool              `json:"is_indoor,omitempty"`
	IsVirtual      bool              `json:"is_virtual,omitempty"`
	IsCommute      bool              `json:"is_commute,omitempty"`
	Source         string            `json:"source,omitempty"`
	SourceFields   map[string]string `json:"source_fields,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
}

func (m *ManualActivityFile) Marshal() ([]byte, error) {
	return json.MarshalIndent(m, "", "  ")
}

func ParseManualActivityFile(data []byte) (*ManualActivityFile, error) {
	var m ManualActivityFile
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
