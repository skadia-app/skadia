package database

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func mapPassageCourseFromRequest(points []model.MapPassageControl) (mapPassageCourse, error) {
	controls := make([]mapPassageControl, len(points))
	for i, c := range points {
		if c.Center == nil {
			return mapPassageCourse{}, ErrSegmentValidation
		}
		controls[i] = mapPassageControl{Center: *c.Center, RadiusM: c.RadiusM}
	}
	return newMapPassageCourse(controls)
}

func (db *DB) searchMapPassages(ctx context.Context, userID string, req model.MapSearch) (any, error) {
	course, err := mapPassageCourseFromRequest(req.Controls)
	if err != nil {
		return nil, err
	}
	search := mapPassageResult{userID: userID, req: req, course: course}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	err = withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, mapIncompleteSQL, userID).Scan(&search.incomplete); err != nil {
			return err
		}
		err := visitMapPassageSources(ctx, tx, userID, req.Filters, req.OutingID, course, func(src mapPassageSource) error {
			return search.visit(ctx, src)
		})
		if err != nil {
			return err
		}
		return search.flush(ctx)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return search.response(ctx)
}

// The reader groups sources by outing. Drop control hits, recordings and
// visibility callbacks before advancing. Only selected rows of the requested
// direction survive an outing, and a detail retains just one clipped shape.
type mapPassageResult struct {
	userID     string
	req        model.MapSearch
	course     mapPassageCourse
	incomplete bool
	outing     mapPassageOuting
	counts     model.MapPassageCounts
	rows       []*mapPassageRow
	retained   int
	detail     *model.MapSearchDetail
	detailRow  *mapPassageRow
}

type mapPassageOuting struct {
	id               string
	forward, reverse []mapPassageCandidate
	rows             map[string]*mapPassageRow
	pending          *model.MapSearchDetail
	bytes            int
}

type mapPassageRow struct {
	item       model.MapPassageItem
	activityID string
	geometry   [32]byte
}

// Estimate retained heap, including slice growth, selection indexes and
// occurrence hashes. Charge variable text separately from fixed-size fields.
// The budget applies to live results, not the number of sources read.
const (
	mapPassageResultBudget   = 64 << 20
	mapPassageCandidateBytes = 1024
	mapPassageRowBytes       = 512
)

func (r *mapPassageRow) size() int {
	n := mapPassageRowBytes + len(r.item.SportType)
	for _, text := range []*string{r.item.Title, r.item.DisplayTitle, r.item.Timezone, r.item.SubType} {
		if text != nil {
			n += len(*text)
		}
	}
	return n
}

func (s *mapPassageResult) visit(ctx context.Context, src mapPassageSource) error {
	if s.req.PassageID != "" && src.OutingID != s.req.OutingID {
		return nil
	}
	if src.OutingID != s.outing.id {
		if err := s.flush(ctx); err != nil {
			return err
		}
		s.outing = mapPassageOuting{id: src.OutingID}
	}
	forward, reverse, err := s.course.measure(ctx, src.Recording, src.AllowEdge)
	if err != nil {
		return err
	}
	if err := s.collect(ctx, src, "forward", forward, &s.outing.forward); err != nil {
		return err
	}
	return s.collect(ctx, src, "reverse", reverse, &s.outing.reverse)
}

func (s *mapPassageResult) collect(ctx context.Context, src mapPassageSource, direction string, passages []CheckpointPassage, dest *[]mapPassageCandidate) error {
	for _, p := range passages {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.outing.bytes += mapPassageCandidateBytes
		if s.retained+s.outing.bytes > mapPassageResultBudget {
			return ErrMapPassageLimit
		}
		candidate := mapPassageCandidate{ActivityID: src.ActivityID, DeviceID: src.DeviceID, DeviceStart: src.DeviceStart, Passage: p}
		candidate.Passage.ControlHits = nil
		*dest = append(*dest, candidate)
		if direction != s.req.Direction {
			continue
		}
		id := s.course.passageID(s.userID, src.ActivityID, direction, p)
		if s.req.PassageID != "" && s.req.PassageID != id {
			continue
		}
		if err := s.keep(ctx, src, id, p); err != nil {
			return err
		}
	}
	return nil
}

// Capture only the visible geometry while this source is still available.
// Delay releasing the requested detail until device and leg selection.
func (s *mapPassageResult) keep(ctx context.Context, src mapPassageSource, id string, p CheckpointPassage) error {
	lines, err := mapPassageLines(ctx, src.Recording, p, src.AllowEdge)
	if err != nil {
		return err
	}
	if s.req.PassageID != "" {
		s.outing.pending, err = passageDetail(ctx, id, src.ActivityID, lines, s.incomplete)
		if err != nil {
			return err
		}
	}
	row := &mapPassageRow{activityID: src.ActivityID, item: model.MapPassageItem{
		ID: id, OutingID: src.OutingID, Title: src.Title, DisplayTitle: src.DisplayTitle,
		StartedAt: p.StartedAt, EndedAt: p.FinishedAt, Timezone: src.Timezone,
		MapSport:  model.MapSport{SportType: src.SportType, SubType: src.SubType, IsElectric: src.IsElectric},
		DurationS: p.ElapsedTimeS, DistanceM: p.DistanceM, ElevationGainM: p.ElevationGainM, Direction: s.req.Direction,
	}}
	s.outing.bytes += row.size()
	if s.retained+s.outing.bytes > mapPassageResultBudget {
		return ErrMapPassageLimit
	}
	row.geometry, err = passageGeometryHash(ctx, lines)
	if err != nil {
		return err
	}
	if s.outing.rows == nil {
		s.outing.rows = make(map[string]*mapPassageRow)
	}
	s.outing.rows[id] = row
	return nil
}

func (s *mapPassageResult) flush(ctx context.Context) error {
	forward, err := selectMapPassages(ctx, s.outing.id, s.outing.forward)
	if err != nil {
		return err
	}
	reverse, err := selectMapPassages(ctx, s.outing.id, s.outing.reverse)
	if err != nil {
		return err
	}
	s.counts.Forward += len(forward)
	s.counts.Reverse += len(reverse)
	selected := forward
	if s.req.Direction == "reverse" {
		selected = reverse
	}
	for i, c := range selected {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := s.course.passageID(s.userID, c.ActivityID, s.req.Direction, c.Passage)
		if s.req.PassageID != "" && id != s.req.PassageID {
			continue
		}
		row := s.outing.rows[id]
		row.item.Occurrence = i + 1
		if s.req.PassageID != "" {
			s.detail, s.detailRow = s.outing.pending, row
			continue
		}
		s.rows = append(s.rows, row)
		s.retained += row.size()
	}
	s.outing = mapPassageOuting{}
	return nil
}
