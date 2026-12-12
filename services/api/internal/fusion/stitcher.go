package fusion

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// dbQuerier abstracts *pgxpool.Pool and pgx.Tx for stitcher SQL operations.
type dbQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// StreamPoint repräsentiert einen GPS-Punkt mit Zeitstempel
type StreamPoint struct {
	Time         time.Time
	Lat          *float64
	Lng          *float64
	AltitudeM    *float64
	SpeedMS      *float64
	DistanceM    *float64
	Heading      *float64
	GPSAccuracyM *float64
}

// StitchConfig konfiguriert den Stitching-Algorithmus
type StitchConfig struct {
	PrimarySource string
	ExtendTrack   bool
	// Tracks maps a recording to its physical streams in leg order.
	Tracks map[string][]string
}

// StitchGPSTracks führt GPS-Streams aus mehreren Quellen zu einem Track zusammen
// und schreibt das Ergebnis in die TEMP TABLE tempName.
//
// tempName: Name der TEMP TABLE (kein Hypertable), in die der fusionierte Track geschrieben wird.
//
//	Die Tabelle muss bereits existieren und einen UNIQUE INDEX auf (time) haben.
//
// mergedID: UUID der neu erstellten merged Activity — wird als activity_id in TEMP gesetzt.
//
// Algorithmus:
// 1. Alle Quell-Streams laden und nach Zeit sortieren
// 2. Unified Timeline aus allen einzigartigen Zeitpunkten erstellen
// 3. Für jeden Zeitpunkt: Primary-Source bevorzugen, sonst Fallback
// 4. Ergebnis per INSERT ON CONFLICT in tempName schreiben
func StitchGPSTracks(
	ctx context.Context,
	q dbQuerier,
	tempName string,
	mergedID string,
	sourceIDs []string,
	config *StitchConfig,
) error {
	allIDs := sourceIDs

	// 1. Alle Streams laden
	streams := make(map[string][]StreamPoint, len(allIDs))
	for _, id := range allIDs {
		tracks := []string{id}
		if config != nil && len(config.Tracks[id]) > 0 {
			tracks = config.Tracks[id]
		}
		var counter legDistance
		for _, track := range tracks {
			points, err := loadGPSStream(ctx, q, track)
			if err != nil {
				return fmt.Errorf("load stream %s: %w", track, err)
			}
			if len(tracks) == 1 {
				streams[id] = points
				break
			}
			counter.appendLeg(points)
			streams[id] = append(streams[id], points...)
		}
	}

	// 2. Unified Timeline: alle einzigartigen Zeitpunkte mit GPS-Daten
	timeSet := make(map[time.Time]struct{})
	for _, points := range streams {
		for _, p := range points {
			if p.Lat != nil && p.Lng != nil {
				timeSet[p.Time] = struct{}{}
			}
		}
	}

	times := make([]time.Time, 0, len(timeSet))
	for t := range timeSet {
		times = append(times, t)
	}
	sortTimes(times)

	// 3. Index-Maps für schnellen Lookup
	indices := make(map[string]map[time.Time]int, len(allIDs))
	for id, points := range streams {
		idx := make(map[time.Time]int, len(points))
		for i, p := range points {
			if p.Lat != nil && p.Lng != nil {
				idx[p.Time] = i
			}
		}
		indices[id] = idx
	}

	var primaryID string
	if config != nil && config.PrimarySource != "" {
		primaryID = config.PrimarySource
	} else if len(allIDs) > 0 {
		primaryID = allIDs[0]
	}

	// 4. Für jeden Zeitpunkt die beste Quelle wählen
	result := make([]StreamPoint, 0, len(times))
	for _, t := range times {
		var bestPoint *StreamPoint

		// Primary-Source zuerst
		if idx, ok := indices[primaryID]; ok {
			if i, found := idx[t]; found {
				p := streams[primaryID][i]
				if p.Lat != nil && p.Lng != nil {
					cp := p
					bestPoint = &cp
				}
			}
		}

		// Fallback: andere Quellen
		if bestPoint == nil {
			for _, id := range allIDs {
				if id == primaryID {
					continue
				}
				if idx, ok := indices[id]; ok {
					if i, found := idx[t]; found {
						p := streams[id][i]
						if p.Lat != nil && p.Lng != nil {
							cp := p
							bestPoint = &cp
							break
						}
					}
				}
			}
		}

		if bestPoint != nil {
			bestPoint.Time = t
			result = append(result, *bestPoint)
		}
	}

	// 5. Ergebnis in TEMP TABLE schreiben
	return writeStitchedStream(ctx, q, tempName, mergedID, result)
}

// legDistance follows the device counter within a recording. A lower first
// reading on the next leg indicates a reset. Continuous counters already
// include the preceding leg and keep the previous offset.
type legDistance struct {
	lastRaw, offset float64
}

func (d *legDistance) appendLeg(points []StreamPoint) {
	first := true
	for i := range points {
		if points[i].DistanceM == nil {
			continue
		}
		raw := *points[i].DistanceM
		if first && raw < d.lastRaw {
			d.offset += d.lastRaw
		}
		first = false
		d.lastRaw = raw
		if d.offset != 0 {
			points[i].DistanceM = new(raw + d.offset)
		}
	}
}

func loadGPSStream(ctx context.Context, q dbQuerier, activityID string) ([]StreamPoint, error) {
	rows, err := q.Query(ctx, `
		SELECT time, lat, lng, altitude_m, speed_ms, distance_m, heading, gps_accuracy_m
		FROM activity_streams
		WHERE activity_id = $1
		ORDER BY time ASC
	`, activityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var points []StreamPoint
	for rows.Next() {
		var p StreamPoint
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.AltitudeM, &p.SpeedMS, &p.DistanceM, &p.Heading, &p.GPSAccuracyM); err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	return points, rows.Err()
}

// writeStitchedStream schreibt die fusionierten GPS-Punkte in die TEMP TABLE tempName.
// tempName hat einen UNIQUE INDEX auf (activity_id, time), daher ON CONFLICT
// (activity_id, time) DO UPDATE. mergedID wird als activity_id für neue Rows
// gesetzt (bei ON CONFLICT nicht überschrieben).
// Distanz-Recompute und Activity-Update entfallen hier — das übernimmt applyFusionTxExtras
// nach finalizeStreamsMerge (auf den finalen activity_streams Rows).
func writeStitchedStream(ctx context.Context, q dbQuerier, tempName, mergedID string, points []StreamPoint) error {
	upsertSQL := fmt.Sprintf(`
		INSERT INTO %s (activity_id, time, lat, lng, altitude_m, speed_ms, distance_m, heading, gps_accuracy_m)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (activity_id, time) DO UPDATE
		SET lat = EXCLUDED.lat, lng = EXCLUDED.lng,
			altitude_m = COALESCE(EXCLUDED.altitude_m, %s.altitude_m),
			speed_ms = COALESCE(EXCLUDED.speed_ms, %s.speed_ms),
			distance_m = COALESCE(EXCLUDED.distance_m, %s.distance_m),
			heading = COALESCE(EXCLUDED.heading, %s.heading),
			gps_accuracy_m = COALESCE(EXCLUDED.gps_accuracy_m, %s.gps_accuracy_m)`,
		tempName, tempName, tempName, tempName, tempName, tempName)

	batch := &pgx.Batch{}
	for _, p := range points {
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		batch.Queue(upsertSQL, mergedID, p.Time, p.Lat, p.Lng, p.AltitudeM, p.SpeedMS, p.DistanceM, p.Heading, p.GPSAccuracyM)
	}
	if batch.Len() > 0 {
		br := q.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				br.Close()
				return fmt.Errorf("upsert stream point batch: %w", err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("batch close: %w", err)
		}
	}
	return nil
}

func sortTimes(times []time.Time) {
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
}
