package komoot

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RoutesImporter imports planned tours (tour_planned) from Komoot as planned routes.
type RoutesImporter struct {
	Client *Client
}

func (i *RoutesImporter) Name() string        { return "routes" }
func (i *RoutesImporter) Description() string { return "Geplante Routen" }
func (i *RoutesImporter) Priority() int       { return 30 }

// Import iterates all tour_planned tours and imports them as planned routes.
func (i *RoutesImporter) Import(ctx context.Context, p KomootImportParams) (*KomootImportResult, error) {
	result := &KomootImportResult{TourActivityMap: make(map[int64]string)}

	// Build knownIDs for incremental sync.
	knownIDs, err := p.DB.GetKnownKomootRouteIDs(ctx, p.UserID)
	if err != nil {
		slog.Warn("komoot routes: cannot build known route IDs set", "reason", importutil.LogReason(err))
		knownIDs = map[int64]bool{}
	}

	// A later page can fail. What is listed by then is imported all the same.
	tours, listErr := i.Client.ListTours(ctx, knownIDs)

	// Filter to tour_planned only
	var planned []Tour
	for _, t := range tours {
		if t.Type == "tour_planned" {
			planned = append(planned, t)
		}
	}

	deleted, err := deletedTours(ctx, p, database.KomootRoute, planned)
	if err != nil {
		return result, fmt.Errorf("komoot routes: %w", err)
	}
	leaveOut := func(tracker *database.ImportTracker, tour Tour) {
		result.LeaveOut(ctx, tracker, importutil.ReviewRouteDeleted, tour.Name)
	}

	// Get user enrichment settings for duplicate detection thresholds
	hausdorffM := 100.0
	lengthDiffKm := 2.0
	settings, err := p.DB.GetEnrichmentSettings(ctx, p.UserID)
	if err != nil {
		slog.Warn("komoot routes: cannot get enrichment settings, using defaults", "reason", importutil.LogReason(err))
	} else {
		hausdorffM = settings.RouteDuplicateHausdorffM
		lengthDiffKm = settings.RouteDuplicateLengthDiffKm
	}

	total := len(planned)
	slog.Info("komoot routes: found planned tours", "count", total)

	var batchIDPtr *string
	if p.BatchID != "" {
		batchIDPtr = &p.BatchID
	}

	for idx, tour := range planned {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if p.OnProgress != nil {
			p.OnProgress(idx+1, total, fmt.Sprintf("routes: %d/%d", idx+1, total))
		}

		logFilename := fmt.Sprintf("%d.gpx", tour.ID)
		tracker := p.DB.NewImportTracker(ctx, p.UserID, "komoot", logFilename, nil, batchIDPtr, model.ImportTypeRoute)
		tracker.Processing(ctx)

		if deleted[tour.ID] {
			leaveOut(tracker, tour)
			continue
		}

		// Download GPX
		gpxBytes, err := i.Client.DownloadGPX(ctx, tour.ID)
		if err != nil {
			result.fail(ctx, tracker, importutil.FailedFileDownload, tour.Name, err)
			continue
		}

		// Parse GPX → GeoJSON + metrics
		geojson, distanceM, elevGain, elevLoss, err := importer.GPXToGeoJSON(gpxBytes)
		if err == nil && geojson == "" {
			err = fmt.Errorf("empty GPX route")
		}
		if err != nil {
			result.fail(ctx, tracker, importutil.FailedFileUnreadable, tour.Name, err)
			continue
		}

		sportType, subType, isElectric := komootRouteSportTuple(tour.Sport, "user_id", p.UserID)
		var subTypePtr *string
		if subType != "" {
			subTypePtr = &subType
		}

		// Source info
		sourceID := fmt.Sprintf("%d", tour.ID)
		sourcePlatform := "komoot"
		sourceURL := fmt.Sprintf("https://www.komoot.com/tour/%d", tour.ID)

		// Total distance: prefer tour.Distance, fallback to calculated
		var totalDistM float64
		if tour.Distance > 0 {
			totalDistM = tour.Distance
		} else {
			totalDistM = distanceM
		}
		totalDistPtr := &totalDistM

		// Duplicate check (3-tier)
		dup, err := importer.CheckRouteDuplicate(
			ctx, p.DB, p.UserID,
			sourcePlatform, sourceID,
			geojson,
			totalDistM,
			hausdorffM,
			lengthDiffKm,
		)
		if err != nil {
			slog.Warn("komoot routes: duplicate check failed", "reason", importutil.LogReason(err))
		}
		if dup != nil {
			slog.Debug("komoot routes: duplicate found", "existing_id", dup.ExistingRouteID, "confidence", dup.Confidence)
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
			continue
		}

		// The account can have deleted the route since the import began.
		if gone, err := deletedTours(ctx, p, database.KomootRoute, []Tour{tour}); err != nil {
			result.fail(ctx, tracker, importutil.FailedEntryNotSaved, tour.Name, err)
			continue
		} else if gone[tour.ID] {
			leaveOut(tracker, tour)
			continue
		}

		// Create route
		profile := "outdoor" // Komoot doesn't expose profile types via API
		routeData := &model.RouteImportData{
			Name:               tour.Name,
			Description:        nil,
			SportType:          sportType,
			SubType:            subTypePtr,
			IsElectric:         isElectric,
			Profile:            profile,
			GeometryGeoJSON:    geojson,
			WaypointsJSON:      "[]",
			SegmentsJSON:       "[]",
			TotalDistanceM:     totalDistPtr,
			TotalElevationGain: &elevGain,
			TotalElevationLoss: &elevLoss,
			SourcePlatform:     &sourcePlatform,
			SourceID:           &sourceID,
			SourceURL:          &sourceURL,
		}

		routeID, err := p.DB.CreateRouteFromImport(ctx, p.UserID, routeData)
		if err != nil {
			result.fail(ctx, tracker, importutil.FailedEntryNotSaved, tour.Name, err)
			continue
		}

		slog.Debug("komoot routes: route created", "route_id", routeID)
		tracker.Completed(ctx, "")
		result.Imported++
	}

	slog.Info("komoot routes import done",
		"imported", result.Imported,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	if listErr != nil {
		return result, fmt.Errorf("komoot routes: list tours: %w", listErr)
	}
	return result, nil
}
