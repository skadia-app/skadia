package garmin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type segmentPointData struct {
	Index typedef.MessageIndex
	Lat   float64
	Lng   float64
}

// parsedSegmentData holds the pure decode output of a segment FIT file.
type parsedSegmentData struct {
	Name         string
	UUID         string
	SportGroup   string
	TrackGeoJSON string
	RouteHash    string
	FileTS       time.Time
	// Disabled is true when the SegmentId message carries Enabled=false.
	Disabled bool
}

// decodeSegment decodes a raw segment FIT payload without any I/O.
// Returns Disabled=true when the file should be silently skipped.
// Returns an error only on FIT decode failure; all other skip conditions
// set Disabled or leave RouteHash empty.
func decodeSegment(raw []byte) (parsedSegmentData, error) {
	fileTS := time.Now().UTC()

	dec := decoder.New(bytes.NewReader(raw), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return parsedSegmentData{}, err
	}

	var (
		segName  string
		segUUID  string
		segSport typedef.Sport
		points   []segmentPointData
		disabled bool
	)

	for i := range fit.Messages {
		msg := &fit.Messages[i]
		switch msg.Num {
		case typedef.MesgNumSegmentId:
			seg := mesgdef.NewSegmentId(msg)
			if seg.Enabled == typedef.BoolFalse {
				disabled = true
			}
			segName = seg.Name
			segUUID = seg.Uuid
			segSport = seg.Sport

		case typedef.MesgNumSegmentPoint:
			sp := mesgdef.NewSegmentPoint(msg)
			if sp.PositionLat == basetype.Sint32Invalid || sp.PositionLong == basetype.Sint32Invalid {
				continue
			}
			lat := float64(sp.PositionLat) * (180.0 / math.Pow(2, 31))
			lng := float64(sp.PositionLong) * (180.0 / math.Pow(2, 31))
			points = append(points, segmentPointData{
				Index: sp.MessageIndex,
				Lat:   lat,
				Lng:   lng,
			})
		}
	}

	if disabled {
		return parsedSegmentData{Disabled: true, FileTS: fileTS}, nil
	}

	if len(points) < 2 {
		return parsedSegmentData{
			UUID:   segUUID,
			FileTS: fileTS,
		}, nil
	}

	// Sort by MessageIndex
	sort.Slice(points, func(i, j int) bool {
		return points[i].Index < points[j].Index
	})

	// Build GeoJSON LineString
	coords := make([]string, len(points))
	hashParts := make([]string, len(points))
	for i, p := range points {
		coords[i] = fmt.Sprintf("[%.7f,%.7f]", p.Lng, p.Lat)
		hashParts[i] = fmt.Sprintf("%.5f,%.5f", p.Lat, p.Lng)
	}
	trackGeoJSON := fmt.Sprintf(`{"type":"LineString","coordinates":[%s]}`, strings.Join(coords, ","))

	// The same course can be a segment of several sports.
	sportGroup := fitSportToSegmentGroup(segSport)
	h := sha256.Sum256([]byte(sportGroup + "|" + strings.Join(hashParts, "|")))
	routeHash := hex.EncodeToString(h[:])

	// Use UUID as name fallback
	name := segName
	if name == "" {
		if segUUID != "" {
			name = segUUID
		} else {
			name = "Imported Segment"
		}
	}

	return parsedSegmentData{
		Name:         name,
		UUID:         segUUID,
		SportGroup:   sportGroup,
		TrackGeoJSON: trackGeoJSON,
		RouteHash:    routeHash,
		FileTS:       fileTS,
	}, nil
}

// processSegmentFIT stores the segment of a Garmin segment FIT file (FileType
// 34) as a private one-way segment, unless the user already has or sees the
// same one.
// If the SegmentId message has Enabled=false the file is silently skipped.
func processSegmentFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	parsed, err := decodeSegment(data)
	if err != nil {
		return err
	}

	if err := storeHealthFIT(ctx, db, fs, data, userID, "segment",
		fmt.Sprintf("segment_%s.fit", parsed.FileTS.Format("20060102_150405")), parsed.FileTS); err != nil {
		return err
	}

	if parsed.Disabled {
		return nil
	}

	if parsed.RouteHash == "" {
		slog.Debug("processSegmentFIT: not enough points, skipping")
		return nil
	}

	oneWay := false
	segmentID, created, err := db.ImportSegment(ctx, userID, &model.SegmentCreate{
		Name:          parsed.Name,
		SportGroup:    parsed.SportGroup,
		SegmentType:   "standard",
		TerrainType:   "standard",
		ClimbType:     "standard",
		Visibility:    "private",
		Bidirectional: &oneWay,
		GeoJSONTrack:  parsed.TrackGeoJSON,
		RouteHash:     &parsed.RouteHash,
	})
	if err != nil {
		return fmt.Errorf("processSegmentFIT: import segment: %w", err)
	}
	if segmentID == "" {
		slog.Debug("processSegmentFIT: similar segment exists, skipping")
		return nil
	}
	if created {
		slog.Info("processSegmentFIT: segment imported", "id", segmentID, "sport_group", parsed.SportGroup)
	}

	// Later activities are matched when they arrive. This run covers the stored
	// ones. The fixed key makes it happen once per segment, also when an earlier
	// import stopped before it was queued.
	if _, _, err := db.SeedSegmentRecalculationRun(ctx, userID, database.SegmentRecalculationScope{
		SegmentID:      segmentID,
		OwnerUserID:    userID,
		OperationID:    "segment-import",
		IdempotencyKey: "segment-import:" + segmentID,
	}, "segment import", map[string]any{"source": database.SegmentImportRunSource}); err != nil {
		return fmt.Errorf("processSegmentFIT: queue activity matching: %w", err)
	}
	return nil
}

// fitSportToSegmentGroup maps a FIT typedef.Sport to the Skadia segment sport_group.
func fitSportToSegmentGroup(sport typedef.Sport) string {
	switch sport {
	case typedef.SportCycling:
		return "bike"
	case typedef.SportRunning, typedef.SportHiking, typedef.SportWalking:
		return "foot"
	case typedef.SportSwimming:
		return "swim"
	case typedef.SportAlpineSkiing, typedef.SportCrossCountrySkiing, typedef.SportSnowboarding,
		typedef.SportSnowshoeing:
		return "ski"
	case typedef.SportPaddling, typedef.SportRowing, typedef.SportKayaking, typedef.SportSailing,
		typedef.SportCanoeing:
		return "paddle"
	default:
		return "generic"
	}
}
