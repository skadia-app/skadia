package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CheckTier1 prüft ob eine Aktivität bereits vorhanden ist (hohe Konfidenz).
// Gibt nil zurück wenn kein Duplikat erkannt wurde.
// fileBytes: Rohdaten der Datei (für SHA256-Hash)
// data: geparste Aktivitätsdaten (kann nil sein)
// garminID, stravaID: Plattform-IDs (0 = nicht vorhanden)
func CheckTier1(ctx context.Context, db *database.DB, userID string, fileBytes []byte, data *model.ActivityData, garminID, stravaID, komootTourID int64) (*DuplicateMatch, error) {
	return checkTier1(ctx, db, userID, fileBytes, data, ImportMetadata{
		GarminActivityID: garminID, StravaActivityID: stravaID, KomootTourID: komootTourID,
	})
}

func checkTier1(ctx context.Context, db *database.DB, userID string, fileBytes []byte, data *model.ActivityData, meta ImportMetadata) (*DuplicateMatch, error) {
	// 1. File-Hash (SHA256)
	// If data already carries a pre-computed hash (e.g. multisport child hashes),
	// use it directly so each child is deduplicated by its own hash, not the parent file hash.
	var hashStr string
	if data != nil && data.FileHash != "" {
		hashStr = data.FileHash
	} else {
		h := sha256.Sum256(fileBytes)
		hashStr = hex.EncodeToString(h[:])
	}
	existing, err := db.CheckDuplicate(ctx, userID, hashStr)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &DuplicateMatch{
			ExistingActivityID: existing.ID,
			Confidence:         "hash",
			MissingFields:      missingFields(existing),
		}, nil
	}

	// A leg is identified by its session hash. The platform ID identifies
	// the entire file, and one-way GPS coverage would also match a full
	// recording that contains this leg.
	if meta.ParentID != "" {
		return nil, nil
	}

	if match, err := platformDuplicate(ctx, db, userID, meta); err != nil || match != nil {
		return match, err
	}

	// 5. GPS Track Identity: bei ähnlicher Startzeit GPS-Tracks auf Identität prüfen.
	// Erkennt selbes Gerät in verschiedenen Formaten (z.B. FIT + GPX vom selben Garmin).
	// Multi-Device-Aufzeichnungen (verschiedene GPS-Sensoren) haben ≥5-15m Drift
	// und fallen unter 98% bei 10m Radius → werden als neue Aktivität importiert
	// und von Tier 2 (Fusion-Queue) als Fusionskandidat erkannt.
	if data != nil && !data.StartedAt.IsZero() {
		trackNew := extractLatLngFromData(data.Streams)
		if len(trackNew) >= 10 {
			from := data.StartedAt.Add(-60 * time.Second)
			to := data.StartedAt.Add(60 * time.Second)
			// Keine Sport-Filterung: verschiedene Exportformate können verschiedene Sport-Typen melden
			firstPoint, _ := recordedTimes(data.Streams)
			candidates, err := db.FindActivitiesByTimeRange(ctx, userID, from, to, firstPoint, "")
			if err != nil {
				return nil, err
			}
			for _, c := range candidates {
				// Repeated laps and a GPS-free second discipline can make a
				// complete ride cover a leg in both directions. Compare the
				// recording window too, allowing source timestamp rounding.
				if same, err := sameLegDuration(ctx, db, &c, data); err != nil {
					return nil, err
				} else if !same {
					continue
				}
				existingStreams, err := db.GetActivityGPSStream(ctx, c.ID)
				if err != nil {
					return nil, fmt.Errorf("load duplicate candidate: %w", err)
				}
				// A trimmed display start must not make a later ride on the
				// same route look like the original. Untrimmed candidates keep
				// their existing tolerance for a delayed first GPS fix.
				if len(existingStreams) > 0 && existingStreams[0].Time.Before(c.StartedAt) &&
					!sameRecordingGPSStart(data.Streams, existingStreams) {
					continue
				}
				if sameRecordingGPS(trackNew, existingStreams) {
					return &DuplicateMatch{
						ExistingActivityID: c.ID,
						Confidence:         "gps_identity",
						MissingFields:      missingFields(&c),
					}, nil
				}
			}
		}
	}

	return nil, nil
}

type sourceID struct {
	id     *int64
	lookup func(context.Context, string, int64) (string, error)
}

func (meta *ImportMetadata) sourceIDs(db *database.DB) []sourceID {
	return []sourceID{
		{&meta.GarminActivityID, db.GetActivityIDByGarminID},
		{&meta.StravaActivityID, db.GetActivityIDByStravaID},
		{&meta.KomootTourID, db.GetActivityIDByKomootTourID},
	}
}

// holder returns the activity of the user that has this ID, or "".
func (source sourceID) holder(ctx context.Context, userID string) (string, error) {
	id, err := source.lookup(ctx, userID, *source.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up activity by platform ID: %w", err)
	}
	return id, nil
}

// A platform may identify another activity even if a file hash already
// matched. Such a match must not redirect a forced replacement. A failed lookup
// is an error: taken for "no such activity", it would add one a second time.
func platformDuplicate(ctx context.Context, db *database.DB, userID string, meta ImportMetadata) (*DuplicateMatch, error) {
	for _, source := range meta.sourceIDs(db) {
		if *source.id <= 0 {
			continue
		}
		id, err := source.holder(ctx, userID)
		if err != nil {
			return nil, err
		}
		if id != "" {
			return &DuplicateMatch{ExistingActivityID: id, Confidence: "platform_id"}, nil
		}
	}
	return nil, nil
}

// Keep the hash owner's pending import resumable without claiming a source
// identifier from another activity. Only the conflicting IDs are removed.
func (meta *ImportMetadata) excludeForeignIDs(ctx context.Context, db *database.DB, userID, owner string) (bool, error) {
	taken := false
	for _, source := range meta.sourceIDs(db) {
		if *source.id <= 0 {
			continue
		}
		id, err := source.holder(ctx, userID)
		if err != nil {
			return false, err
		}
		if id != "" && id != owner {
			if source.id == &meta.StravaActivityID {
				meta.excludedStravaID = *source.id
			}
			*source.id = 0
			taken = true
		}
	}
	return taken, nil
}

// MatchesActivityRecording checks one already identified account-owned holder,
// without using its edited display start to discover candidates. A hash that
// identifies another original takes precedence over spatial resemblance.
func MatchesActivityRecording(ctx context.Context, db *database.DB, userID, activityID string, fileBytes []byte, data *model.ActivityData) (bool, error) {
	holder, err := db.GetActivity(ctx, activityID)
	if err != nil || holder == nil || holder.UserID != userID {
		return false, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(fileBytes))
	original, err := db.CheckDuplicate(ctx, userID, hash)
	if err != nil {
		return false, err
	}
	if original != nil {
		return original.ID == activityID, nil
	}
	fusionResult, err := db.IsFusionResult(ctx, userID, activityID)
	if err != nil || fusionResult {
		return false, err
	}
	if data == nil || data.SportType == "multisport" || holder.SportType == "multisport" {
		return false, nil
	}
	if same, err := sameLegDuration(ctx, db, holder, data); err != nil || !same {
		return false, err
	}
	track := extractLatLngFromData(data.Streams)
	if len(track) < 10 {
		// Without a matching original or GPS evidence, another export format
		// may import separately. A timestamp or platform ID alone is not proof.
		return false, nil
	}
	stored, err := db.GetActivityGPSStream(ctx, activityID)
	if err != nil || len(stored) < 10 {
		return false, err
	}
	return sameRecordingGPSStart(data.Streams, stored) && sameRecordingGPS(track, stored), nil
}

// Trimming changes the display window, not the original recording time.
// Keep the normal timestamp tolerance; the same route later is not proof
// of the same recording. Stored GPS points are ordered chronologically.
func sameRecordingGPSStart(incoming []model.StreamPoint, stored []database.GPSStreamPoint) bool {
	if len(stored) == 0 || stored[0].Time.IsZero() {
		return false
	}
	var rawStart time.Time
	for _, point := range incoming {
		if point.Lat != nil && point.Lng != nil && (rawStart.IsZero() || point.Time.Before(rawStart)) {
			rawStart = point.Time
		}
	}
	return !rawStart.IsZero() && math.Abs(rawStart.Sub(stored[0].Time).Seconds()) <= 60
}

func sameRecordingGPS(incoming []LatLng, stored []database.GPSStreamPoint) bool {
	if len(incoming) < 10 || len(stored) < 10 {
		return false
	}
	existing := make([]LatLng, len(stored))
	for i, point := range stored {
		existing[i] = LatLng{Lat: point.Lat, Lng: point.Lng}
	}
	// A partial route is a fusion candidate. Identity requires 98% coverage
	// within 10 m in both directions, not one route merely containing another.
	a, b := subsample(incoming, 300), subsample(existing, 300)
	return overlapDirection(a, b, 10) >= 98 && overlapDirection(b, a, 10) >= 98
}

// sameLegDuration reports whether a file is as long as a stored multisport leg;
// it is true for an activity that is no leg.
//
// A legacy leg can report a duration that excludes long record gaps.
// Compare the actual windows when available, retaining the elapsed
// fallback for imports without an end timestamp. A trimmed or split leg
// shows only its part, so the recorded points are compared instead.
func sameLegDuration(ctx context.Context, db *database.DB, leg *model.Activity, incoming *model.ActivityData) (bool, error) {
	if leg.ParentID == nil {
		return true, nil
	}
	storedFrom, storedTo, edited, err := db.EditedRecordingTimes(ctx, leg.ID)
	if err != nil {
		return false, err
	}
	if from, to := recordedTimes(incoming.Streams); edited && !from.IsZero() {
		return similarDuration(storedTo.Sub(storedFrom).Seconds(), to.Sub(from).Seconds()), nil
	}
	var stored float64
	if leg.EndedAt != nil && leg.EndedAt.After(leg.StartedAt) {
		stored = leg.EndedAt.Sub(leg.StartedAt).Seconds()
	} else if leg.ElapsedTimeS != nil {
		stored = float64(*leg.ElapsedTimeS)
	}
	duration := float64(incoming.ElapsedTimeS)
	if incoming.EndedAt.After(incoming.StartedAt) {
		duration = incoming.EndedAt.Sub(incoming.StartedAt).Seconds()
	}
	return similarDuration(stored, duration), nil
}

// sameLegStart reports whether a leg and a session of a changed file began at
// the same time. A trimmed leg starts later than its recording did, so the first
// recorded points are compared instead. leg is nil if there is none.
func sameLegStart(ctx context.Context, db *database.DB, leg *model.Activity, incoming *model.ActivityData) (bool, error) {
	if leg == nil || leg.StartedAt.Equal(incoming.StartedAt) {
		return leg != nil, nil
	}
	stored, _, edited, err := db.EditedRecordingTimes(ctx, leg.ID)
	from, _ := recordedTimes(incoming.Streams)
	return edited && !from.IsZero() && stored.Equal(from), err
}

func similarDuration(stored, incoming float64) bool {
	return stored <= 0 || incoming <= 0 || math.Abs(stored-incoming) <= math.Max(5, 0.02*stored)
}

// recordedTimes returns the times of the first and the last point; both are
// zero without points.
func recordedTimes(points []model.StreamPoint) (from, to time.Time) {
	for _, p := range points {
		if from.IsZero() || p.Time.Before(from) {
			from = p.Time
		}
		if p.Time.After(to) {
			to = p.Time
		}
	}
	return from, to
}

// CheckTier2 compares one activity with all partners of FindFusionCandidates and
// returns the matches (GPS coverage >= threshold in percent). timeWindowMin is
// the time window of the search (default 30). The candidate job compares pair by
// pair (Tier2Comparer); this is the reference its tests compare with.
func CheckTier2(ctx context.Context, db *database.DB, userID string, activityID string, threshold float64, timeWindowMin int) ([]FusionCandidate, error) {
	partnerIDs, err := db.FindFusionCandidates(ctx, userID, activityID, timeWindowMin)
	if err != nil {
		return nil, err
	}
	var results []FusionCandidate
	comparer := NewTier2Comparer(db, userID, threshold)
	for _, partnerID := range partnerIDs {
		candidate, err := comparer.Compare(ctx, activityID, partnerID)
		if err != nil {
			return nil, err
		}
		if candidate != nil {
			results = append(results, *candidate)
		}
	}
	return results, nil
}

// Tier2CompareVersion is the version of the comparison of two recordings. It is
// part of the fingerprint of stored results (database.LoadFusionPass): a result
// of another version is compared again. Raise it with every change that can give
// a different FusionCandidate for the same recordings, in Compare or in anything
// it uses: loadFusionRoute, validLatLngs, routeCoverage and countFields.
// TestTier2CompareVersion_Golden fails when such a change is forgotten.
const Tier2CompareVersion = 1

// Tier2 comparison rules, part of Tier2CompareVersion.
const (
	tier2MinPoints = 10 // a shorter route matches nothing
	tier2RadiusM   = 50 // distance at which a point lies on the other route
)

// Tier2Comparer compares the routes of recordings that ran at the same time.
// It keeps the route of the last first activity, so ordering the pairs by it
// avoids reading that stream again.
type Tier2Comparer struct {
	db        *database.DB
	userID    string
	threshold float64
	lastID    string
	lastRoute gpsRoute
}

// NewTier2Comparer returns a comparer for one user. threshold is the GPS
// threshold in percent (default 75).
func NewTier2Comparer(db *database.DB, userID string, threshold float64) *Tier2Comparer {
	if threshold <= 0 {
		threshold = model.DefaultGPSDuplicateThreshold
	}
	return &Tier2Comparer{db: db, userID: userID, threshold: threshold}
}

// Compare returns the candidate for the pair, or nil when the routes do not
// match. The values do not depend on the order of the two activities.
// Changed results need a new Tier2CompareVersion.
func (c *Tier2Comparer) Compare(ctx context.Context, idA, idB string) (*FusionCandidate, error) {
	if c.lastID != idA {
		route, err := loadFusionRoute(ctx, c.db, c.userID, idA)
		if err != nil {
			return nil, fmt.Errorf("load reference GPS: %w", err)
		}
		c.lastID, c.lastRoute = idA, route
	}
	if len(c.lastRoute.points) < tier2MinPoints {
		return nil, nil
	}
	routeB, err := loadFusionRoute(ctx, c.db, c.userID, idB)
	if err != nil {
		return nil, fmt.Errorf("load candidate GPS: %w", err)
	}
	if len(routeB.points) < tier2MinPoints {
		return nil, nil
	}

	// Route coverage against the full polyline, so long tracks are not
	// penalised for sparse subsampling (50 m radius). A pair is a candidate
	// when either track lies on the other (max); the stored value is the
	// mutual coverage (min). Automatic grouping also checks distances
	// because one leg of a return trip can cover the entire route.
	// The projection depends on the order of the tracks, so the order is fixed.
	first, second := c.lastRoute, routeB
	if idA > idB {
		first, second = second, first
	}
	firstInSecond, secondInFirst := routeCoverage(first, second, tier2RadiusM)
	if math.Max(firstInSecond, secondInFirst) < c.threshold {
		return nil, nil
	}

	var timeDiff float64
	actA, err := c.db.GetActivity(ctx, idA)
	if err != nil {
		return nil, fmt.Errorf("load reference activity: %w", err)
	}
	actB, err := c.db.GetActivity(ctx, idB)
	if err != nil {
		return nil, fmt.Errorf("load candidate activity: %w", err)
	}
	if actA != nil && actB != nil {
		timeDiff = math.Abs(actB.StartedAt.Sub(actA.StartedAt).Seconds())
	}
	return &FusionCandidate{
		ActivityIDA:    idA,
		ActivityIDB:    idB,
		OverlapPercent: math.Min(firstInSecond, secondInFirst),
		FieldRichnessA: countFields(actA),
		FieldRichnessB: countFields(actB),
		TimeDiffSec:    timeDiff,
	}, nil
}

// loadFusionRoute reads each underlying stream at full resolution. Keep the
// leg boundaries for segment indexing but sample the entire route together
// so a short leg has the same weight as in an uninterrupted recording.
// Changed routes need a new Tier2CompareVersion.
func loadFusionRoute(ctx context.Context, db *database.DB, userID, activityID string) (gpsRoute, error) {
	ids, err := db.GetFusionTrackIDs(ctx, userID, activityID)
	if err != nil {
		return gpsRoute{}, err
	}
	var route gpsRoute
	for _, id := range ids {
		stream, err := db.GetActivityGPSStream(ctx, id)
		if err != nil {
			return gpsRoute{}, err
		}
		leg := make([]LatLng, len(stream))
		for i, p := range stream {
			leg[i] = LatLng{Lat: p.Lat, Lng: p.Lng}
		}
		leg = validLatLngs(leg)
		if len(leg) == 0 {
			continue
		}
		if len(route.points) == 0 {
			route.points = leg
		} else {
			route.breaks = append(route.breaks, len(route.points))
			route.points = append(route.points, leg...)
		}
	}
	return route, nil
}

// extractLatLngFromData extrahiert lat/lng aus geparsten StreamPoints (filtert nil).
func extractLatLngFromData(streams []model.StreamPoint) []LatLng {
	out := make([]LatLng, 0, len(streams))
	for _, s := range streams {
		if s.Lat != nil && s.Lng != nil {
			out = append(out, LatLng{Lat: *s.Lat, Lng: *s.Lng})
		}
	}
	return out
}

// countFields zählt wie viele Metrik-Felder einer Aktivität gesetzt sind.
// database.fusionSideInputsSQL uses the same fields and conditions; keep both in
// step. Changed counts need a new Tier2CompareVersion.
func countFields(a *model.Activity) int {
	if a == nil {
		return 0
	}
	n := 0
	if a.AvgHeartRate != nil && *a.AvgHeartRate > 0 {
		n++
	}
	if a.MaxHeartRate != nil && *a.MaxHeartRate > 0 {
		n++
	}
	if a.AvgPowerW != nil && *a.AvgPowerW > 0 {
		n++
	}
	if a.MaxPowerW != nil && *a.MaxPowerW > 0 {
		n++
	}
	if a.AvgCadence != nil && *a.AvgCadence > 0 {
		n++
	}
	if a.AvgTemperatureC != nil && *a.AvgTemperatureC != 0 {
		n++
	}
	if a.ElevationGainM != nil && *a.ElevationGainM > 0 {
		n++
	}
	if a.DistanceM != nil && *a.DistanceM > 0 {
		n++
	}
	return n
}

// missingFields gibt die Namen aller fehlenden Metriken (nil oder 0) zurück.
func missingFields(a *model.Activity) []string {
	fields := make([]string, 0, 8)
	if a.AvgHeartRate == nil || *a.AvgHeartRate == 0 {
		fields = append(fields, "avg_heart_rate")
	}
	if a.MaxHeartRate == nil || *a.MaxHeartRate == 0 {
		fields = append(fields, "max_heart_rate")
	}
	if a.AvgPowerW == nil || *a.AvgPowerW == 0 {
		fields = append(fields, "avg_power_w")
	}
	if a.MaxPowerW == nil || *a.MaxPowerW == 0 {
		fields = append(fields, "max_power_w")
	}
	if a.AvgCadence == nil || *a.AvgCadence == 0 {
		fields = append(fields, "avg_cadence")
	}
	if a.AvgTemperatureC == nil || *a.AvgTemperatureC == 0 {
		fields = append(fields, "avg_temperature_c")
	}
	if a.ElevationGainM == nil || *a.ElevationGainM == 0 {
		fields = append(fields, "elevation_gain_m")
	}
	return fields
}
