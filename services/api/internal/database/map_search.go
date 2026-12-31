package database

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:embed map_search.sql
var mapSearchTemplate string

//go:embed map_search_allowed.sql
var mapAllowedTemplate string

// Only detail requests enumerate the selected outing's devices before
// looking up lines. Both paths verify membership and geometry below.
var mapSearchSQL = mapQuery("")
var mapSelectedSQL = mapQuery(`AND h.activity_id = ANY(ARRAY(
 WITH own AS MATERIALIZED (
    SELECT id AS outing_id, user_id FROM activities WHERE id = $8 AND user_id = $1
 ), ` + outingRecordingCandidatesSQL + `
 SELECT id FROM candidates
))`)

func mapQuery(selection string) string {
	return strings.NewReplacer(
		"{{selection}}", selection,
		"{{allowed}}", mapAllowedSQL("$8", "$9", ""),
	).Replace(mapSearchTemplate)
}

func mapAllowedSQL(outing, transition, currentSport string) string {
	return strings.NewReplacer(
		"{{outing}}", outing,
		"{{currentSport}}", currentSport,
		"{{transition}}", transition,
		"{{parent}}", multisportParentIDSQL,
		"{{windowEdited}}", WindowEditedSQL("l.id"),
	).Replace(mapAllowedTemplate)
}

// ErrMapSearchChanged means the next page no longer belongs to the same result.
var ErrMapSearchChanged = errors.New("map search changed")

// A failed refresh remains in the queue. Masking is always repeated on read,
// but saved lines can be missing until their rebuild succeeds.
const mapIncompleteSQL = `
 SELECT EXISTS (SELECT FROM privacy_track_refreshes WHERE user_id = $1)
 OR EXISTS (SELECT FROM activity_derived_recompute_queue WHERE user_id = $1 AND rebuild_track_at IS NOT NULL)
 OR EXISTS (SELECT FROM counting_changes WHERE user_id = $1 AND activity_id IS NOT NULL)
 OR EXISTS (SELECT FROM counting_companion_changes WHERE user_id = $1 AND activity_id IS NOT NULL)`

// SearchMap dispatches area and passage searches.
func (db *DB) SearchMap(ctx context.Context, userID string, req model.MapSearch) (any, error) {
	if req.Mode == "passages" {
		return db.searchMapPassages(ctx, userID, req)
	}
	area, err := makeSearchArea(req.Area)
	if err != nil {
		return nil, err
	}
	var result any
	err = withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		var incomplete bool
		if err := tx.QueryRow(ctx, mapIncompleteSQL, userID).Scan(&incomplete); err != nil {
			return err
		}
		var selected *string
		if req.OutingID != "" {
			selected = &req.OutingID
		}
		args := []any{userID, req.Filters, area.boxes[0], area.boxes[1], area.shape, area.radius, area.worlds, selected, transitionSport, mapWorldM, mapSphereM}
		sports, filtered := req.Filters["sport_type"]
		none := filtered && sports == ""
		var readErr error
		if selected != nil {
			if none {
				return pgx.ErrNoRows
			}
			result, readErr = readMapDetail(ctx, tx, args, req.OutingID, incomplete)
		} else {
			result, readErr = readMapPage(ctx, tx, userID, args, req, incomplete, none)
		}
		return readErr
	})
	return result, err
}

const mapDetailSQL = `
 SELECT id::text,ST_AsGeoJSON(geom,15),ST_XMin(geom),ST_YMin(geom),ST_XMax(geom),ST_YMax(geom)
 FROM matched WHERE draw ORDER BY id`

func readMapDetail(ctx context.Context, tx pgx.Tx, args []any, id string, incomplete bool) (*model.MapSearchDetail, error) {
	rows, err := tx.Query(ctx, mapSelectedSQL+mapDetailSQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := &model.MapSearchDetail{ID: id, Incomplete: incomplete, BBox: [4]float64{180, 90, -180, -90}}
	for rows.Next() {
		var line model.MapLine
		var x1, y1, x2, y2 float64
		if err := rows.Scan(&line.TrackID, &line.Geometry, &x1, &y1, &x2, &y2); err != nil {
			return nil, err
		}
		d.Lines = append(d.Lines, line)
		d.BBox = [4]float64{min(d.BBox[0], x1), min(d.BBox[1], y1), max(d.BBox[2], x2), max(d.BBox[3], y2)}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(d.Lines) == 0 {
		return nil, pgx.ErrNoRows
	}
	return d, nil
}

// Only matching legs explain the sport of a matching combined track.
// Across devices an outing may still have several lines to draw.
var mapListSQL = `
 , outings AS (
    SELECT h.outing_id,
           array_agg(h.id::text ORDER BY h.id) FILTER (WHERE draw AND n = 1) AS ids,
           string_agg(sha256(ST_AsBinary(h.geom)), ''::bytea ORDER BY h.id)
               FILTER (WHERE draw AND n = 1) AS fingerprint,
           jsonb_agg(DISTINCT jsonb_build_object(
               'sport_type', sport->>0, 'sub_type', sport->>1, 'is_electric', h.is_electric))
               FILTER (WHERE h.parent_id IS NOT NULL OR NOT has_parts) AS matching
    FROM matched h CROSS JOIN LATERAL jsonb_array_elements(h.sports) WITH ORDINALITY t(sport,n)
    GROUP BY h.outing_id
 )
 SELECT ` + activitySummarySQL("a") + `, o.ids, o.matching, o.fingerprint
 FROM outings o JOIN activities a ON a.id=o.outing_id AND a.user_id IS NOT DISTINCT FROM $1
 ORDER BY a.started_at DESC,a.id DESC`

// A cursor lets the inspector's batched metadata readers use the same
// snapshot. Only one batch, the requested page and an anchor page are kept.
// Hash the ordered previews and their allowed geometry, not an activity count
// or a timestamp that can stay unchanged through an edit.
func readMapPage(ctx context.Context, tx pgx.Tx, userID string, args []any, req model.MapSearch, incomplete, none bool) (*model.MapSearchPage, error) {
	page := &model.MapSearchPage{Items: []model.MapSearchItem{}, Limit: req.Limit, Offset: req.Offset, Incomplete: incomplete}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if err := enc.Encode([]any{userID, req.Area, req.Filters, incomplete}); err != nil {
		return nil, err
	}
	if !none {
		if _, err := tx.Exec(ctx, "DECLARE map_outings NO SCROLL CURSOR FOR "+mapSearchSQL+mapListSQL, args...); err != nil {
			return nil, fmt.Errorf("open map search: %w", err)
		}
		if err := collectMapOutings(ctx, tx, userID, page, req.AnchorID, enc); err != nil {
			return nil, err
		}
	}
	page.Revision = hex.EncodeToString(hash.Sum(nil))
	if req.Revision != "" && req.Revision != page.Revision {
		return nil, ErrMapSearchChanged
	}
	if next := page.Offset + len(page.Items); next < page.Total {
		page.NextOffset = &next
	}
	return page, nil
}

func collectMapOutings(ctx context.Context, tx pgx.Tx, userID string, page *model.MapSearchPage, anchor string, enc *json.Encoder) error {
	window := mapPageWindow{anchor: anchor}
	for {
		batch, err := nextMapBatch(ctx, tx, userID)
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, row := range batch {
			if err := enc.Encode(row); err != nil {
				return err
			}
			window.include(page, row.MapSearchItem)
			addOuting(&page.Totals, row.ActivitySummary)
			page.Total++
		}
	}
}

type mapPageWindow struct {
	anchor string
	prefix []model.MapSearchItem
}

// Keep the first page until we find the anchor. Switch to its prefix and
// continue filling it even if the next row is in a new database batch.
func (w *mapPageWindow) include(page *model.MapSearchPage, item model.MapSearchItem) {
	if w.anchor != "" {
		if len(w.prefix) == page.Limit {
			w.prefix = w.prefix[:0]
		}
		if item.ID == w.anchor {
			page.Offset = page.Total - len(w.prefix)
			page.Items = w.prefix
			w.anchor = ""
		} else {
			w.prefix = append(w.prefix, item)
		}
	}
	if page.Total >= page.Offset && len(page.Items) < page.Limit {
		page.Items = append(page.Items, item)
	}
}

type mapRow struct {
	model.MapSearchItem
	Fingerprint []byte
}

func nextMapBatch(ctx context.Context, tx pgx.Tx, userID string) ([]mapRow, error) {
	rows, err := tx.Query(ctx, "FETCH FORWARD 512 FROM map_outings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []mapRow
	var previews []model.TrackPreviewItem
	var ids []string
	index := map[string]int{}
	for rows.Next() {
		var item model.TrackPreviewItem
		var row mapRow
		if err := rows.Scan(append(activitySummaryDest(&item.ActivitySummary), &item.TrackIDs, &row.Sports, &row.Fingerprint)...); err != nil {
			return nil, err
		}
		item.Tags = []model.TrackPreviewTag{}
		index[item.ID] = len(ids)
		ids = append(ids, item.ID)
		previews = append(previews, item)
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil || len(batch) == 0 {
		return nil, err
	}
	if err := loadTrackPreviewTags(ctx, tx, userID, ids, previews, index); err != nil {
		return nil, err
	}
	if err := loadTrackPreviewPhotos(ctx, tx, userID, ids, previews, index); err != nil {
		return nil, err
	}
	for i := range batch {
		batch[i].TrackPreviewItem = previews[i]
	}
	return batch, nil
}

func addOuting(t *model.MapTotals, a model.ActivitySummary) {
	if t.Last == nil {
		t.Last, t.LastTimezone = &a.StartedAt, a.Timezone
	}
	t.First, t.FirstTimezone = &a.StartedAt, a.Timezone
	add := func(metric *model.MapSum, value *float64) {
		if value == nil {
			return
		}
		if metric.Sum == nil {
			metric.Sum = new(float64)
		}
		*metric.Sum += *value
		metric.Count++
	}
	add(&t.Distance, a.DistanceM)
	add(&t.Ascent, a.ElevationGainM)
	duration := a.MovingTimeS
	if duration == nil && a.ElapsedTimeS != nil {
		duration = a.ElapsedTimeS
		t.ElapsedCount++
	}
	if duration != nil {
		add(&t.Duration, new(float64(*duration)))
	}
}
