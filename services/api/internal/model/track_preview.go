package model

// TrackPreviewsRequest is the request payload for POST /api/v1/activities/track-previews.
type TrackPreviewsRequest struct {
	ActivityIDs []string `json:"activity_ids"`
	Limit       int      `json:"limit"`
	Offset      int      `json:"offset"`
	// IncludeLine adds track_geojson and IncludeNet adds without_lifts.
	IncludeLine bool `json:"include_line"`
	IncludeNet  bool `json:"include_net"`
}

// TrackPreviewTag is a minimal tag summary attached to a track preview item.
type TrackPreviewTag struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// TrackPreviewPhoto is the primary thumbnail/preview media descriptor for a track preview item.
type TrackPreviewPhoto struct {
	ID         string `json:"id"`
	IsVideo    bool   `json:"is_video"`
	ThumbURL   string `json:"thumb_url"`
	CardURL    string `json:"card_url"`
	PreviewURL string `json:"preview_url"`
}

// TrackPreviewItem holds activity metadata, tags, lead photo, and the bbox for map track inspection.
// TrackIDs are the requested activities the item represents and BBox is the
// extent of their tracks. They differ from ID when the item is the primary
// recording of a group.
type TrackPreviewItem struct {
	ActivitySummary
	TrackIDs   []string           `json:"track_ids"`
	Tags       []TrackPreviewTag  `json:"tags"`
	PhotoCount int                `json:"photo_count"`
	FirstPhoto *TrackPreviewPhoto `json:"first_photo,omitempty"`
	BBox       *[4]float64        `json:"bbox,omitempty"` // [minLng, minLat, maxLng, maxLat]
	// TrackGeoJSON is a line for a small picture of the whole activity, not only
	// of TrackIDs: one per leg of a multisport activity, without virtual ones.
	// Like BBox it is not cut at privacy zones, so both are only for the owner.
	TrackGeoJSON *string       `json:"track_geojson,omitempty"`
	WithoutLifts *WithoutLifts `json:"without_lifts,omitempty"`
}

// TrackPreviewsResponse is the paginated response for POST /api/v1/activities/track-previews.
type TrackPreviewsResponse struct {
	Items []TrackPreviewItem `json:"items"`
	Total int                `json:"total"`
}
