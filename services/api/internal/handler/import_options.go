package handler

import (
	"cmp"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

type importOptionsRequest struct {
	Categories []string                  `json:"categories"`
	From       *string                   `json:"date_from"`
	Through    *string                   `json:"date_to"`
	Strategy   importer.ConflictStrategy `json:"conflict_strategy"`

	// IncludeDeleted imports deleted activities of a Garmin export again.
	IncludeDeleted bool `json:"include_deleted"`

	// Older API clients send inclusive RFC 3339 instants under the Go field names.
	LegacyFrom     *time.Time                `json:"DateFrom"`
	LegacyTo       *time.Time                `json:"DateTo"`
	LegacyStrategy importer.ConflictStrategy `json:"ConflictStrategy"`
}

// resolveImportOptions fixes the account's calendar boundaries before the job
// starts. A request without calendar dates needs no account lookup.
func (h *Handler) resolveImportOptions(w http.ResponseWriter, r *http.Request, userID string, req importOptionsRequest) (importer.ImportOptions, bool) {
	invalid := func(detail string) (importer.ImportOptions, bool) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", detail, r.URL.Path)
		return importer.ImportOptions{}, false
	}
	strategy := cmp.Or(req.Strategy, req.LegacyStrategy, importer.StrategyEnrichMissing)
	if !model.ValidConflictStrategy(string(strategy)) || (req.LegacyStrategy != "" && req.LegacyStrategy != strategy) {
		return invalid("invalid conflict strategy")
	}
	opts := importer.ImportOptions{Categories: req.Categories, ConflictStrategy: strategy, IncludeDeleted: req.IncludeDeleted}
	if req.From == nil && req.Through == nil {
		opts.DateFrom = req.LegacyFrom
		if req.LegacyTo != nil {
			if req.LegacyFrom != nil && req.LegacyTo.Before(*req.LegacyFrom) {
				return invalid("invalid import date range")
			}
			opts.DateUntil = new(req.LegacyTo.Add(time.Nanosecond))
		}
		return opts, true
	}
	if req.LegacyFrom != nil || req.LegacyTo != nil {
		return invalid("cannot mix calendar dates and timestamps")
	}

	zone, err := h.DB.AccountTimeZone(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to read account time zone", r.URL.Path)
		return importer.ImportOptions{}, false
	}
	_, loc := timezone.Resolve(zone)
	// For a single bound, compute that day's interval and keep only the
	// requested edge. The next local day may be more or less than 24h away.
	start, end, err := timezone.CivilRange(*cmp.Or(req.From, req.Through), *cmp.Or(req.Through, req.From), loc)
	if err != nil {
		return invalid("invalid import date range")
	}
	if req.From != nil {
		opts.DateFrom = &start
	}
	if req.Through != nil {
		opts.DateUntil = &end
	}
	return opts, true
}
