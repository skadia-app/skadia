package handler

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// ResponsePassedSummit is a handler-internal DTO for database.PassedSummit.
// It avoids serialising DB types directly (DTO-layer isolation).
type ResponsePassedSummit struct {
	OsmID    int64    `json:"osm_id"`
	OsmType  string   `json:"osm_type,omitempty"` // "N", "W" or "R"; node and way ids overlap
	Name     string   `json:"name"`
	EleM     *float64 `json:"ele_m,omitempty"`
	Category string   `json:"category,omitempty"`
	DistM    float64  `json:"dist_m"`
	Lat      float64  `json:"lat"`
	Lng      float64  `json:"lng"`
}

// toResponseSummit maps a database.PassedSummit to a ResponsePassedSummit DTO.
func toResponseSummit(s database.PassedSummit) ResponsePassedSummit {
	return ResponsePassedSummit{
		OsmID:    s.OsmID,
		OsmType:  s.OsmType,
		Name:     s.Name,
		EleM:     s.EleM, // *float64 pointer copy — no precision loss
		Category: s.Category,
		DistM:    float64(s.DistM),
		Lat:      s.Lat,
		Lng:      s.Lng,
	}
}

// toResponseSummits maps the summits along a route to their DTOs. The result is
// never nil.
func toResponseSummits(summits []database.PassedSummit) []ResponsePassedSummit {
	resp := make([]ResponsePassedSummit, 0, len(summits))
	for _, s := range summits {
		resp = append(resp, toResponseSummit(s))
	}
	return resp
}

// summitDetectionRadiusM returns the distance within which the user counts a
// summit as passed. Without a database, a user or readable settings it is the
// default; failure is the log text for the last case.
func (h *Handler) summitDetectionRadiusM(ctx context.Context, userID, failure string) float64 {
	const defaultRadiusM = 80.0 // matches Migration 000318 DEFAULT
	if h.DB == nil || userID == "" {
		return defaultRadiusM
	}
	settings, err := h.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		slog.Warn(failure, "user_id", userID, "error", err)
		return defaultRadiusM
	}
	if settings == nil {
		return defaultRadiusM
	}
	return settings.SummitDetectionRadiusM
}
