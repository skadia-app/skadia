package workshop

type ConversionConflict struct {
	Code       string           `json:"code"`
	ActivityID string           `json:"activityId,omitempty"`
	PartID     string           `json:"partId,omitempty"`
	Mount      *Span            `json:"mount,omitempty"`
	Source     *ConversionEvent `json:"source,omitempty"`
	Target     *ConversionEvent `json:"target,omitempty"`
}
