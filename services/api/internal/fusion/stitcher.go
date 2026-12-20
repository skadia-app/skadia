package fusion

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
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
// 4. Update the existing timeline with the chosen GPS values.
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

// StreamWindowSQL applies each recording or leg's own bounds before combining
// streams. An edit keeps discarded measurements in the original stream.
const StreamWindowSQL = ` AND EXISTS (
 SELECT FROM activities a
 WHERE a.id=activity_streams.activity_id AND activity_streams.time >= a.started_at
   AND activity_streams.time <= ` + activitytime.RecordedUntilSQL + `
)`

func loadGPSStream(ctx context.Context, q dbQuerier, activityID string) ([]StreamPoint, error) {
	rows, err := q.Query(ctx, `
		SELECT time, lat, lng, altitude_m, speed_ms, distance_m, heading, gps_accuracy_m
		FROM activity_streams
		WHERE activity_id = $1`+StreamWindowSQL+`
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

// Update only timestamps already admitted by the unified timeline.
func writeStitchedStream(ctx context.Context, q dbQuerier, tempName, mergedID string, points []StreamPoint) error {
	updateSQL := fmt.Sprintf(`
  UPDATE %s SET lat=$3,lng=$4,
   altitude_m=COALESCE($5,altitude_m), speed_ms=COALESCE($6,speed_ms),
   distance_m=COALESCE($7,distance_m), heading=COALESCE($8,heading),
   gps_accuracy_m=COALESCE($9,gps_accuracy_m)
  WHERE activity_id=$1 AND time=$2`, tempName)
	batch := &pgx.Batch{}
	for _, p := range points {
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		batch.Queue(updateSQL, mergedID, p.Time, p.Lat, p.Lng, p.AltitudeM, p.SpeedMS, p.DistanceM, p.Heading, p.GPSAccuracyM)
	}
	if batch.Len() > 0 {
		br := q.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				br.Close()
				return fmt.Errorf("update stream point batch: %w", err)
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
