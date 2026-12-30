package database

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (s *mapPassageResult) response(ctx context.Context) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.req.PassageID != "" {
		if err := s.validateDetail(); err != nil {
			return nil, err
		}
		return s.detail, nil
	}
	slices.SortFunc(s.rows, s.compare)
	page := &model.MapPassagePage{
		Total: len(s.rows), Limit: s.req.Limit, Offset: s.req.Offset, Incomplete: s.incomplete,
		Counts: s.counts, Items: make([]model.MapPassageItem, 0, s.req.Limit),
	}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if err := enc.Encode([]any{s.userID, s.course.key, s.req.Filters, s.req.Direction, s.req.Sort, s.req.Order, s.incomplete, s.counts}); err != nil {
		return nil, err
	}
	for i, row := range s.rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := enc.Encode(row.item); err != nil {
			return nil, err
		}
		hash.Write(row.geometry[:])
		if row.item.ID == s.req.AnchorID {
			page.Offset = i - i%page.Limit
		}
	}
	page.Revision = hex.EncodeToString(hash.Sum(nil))
	if s.req.Revision != "" && s.req.Revision != page.Revision {
		return nil, ErrMapSearchChanged
	}
	// Clamp only the slice index. A client can request an offset close to
	// the integer limit, so never add the limit to that untrusted value.
	start := min(page.Offset, page.Total)
	end := min(start+page.Limit, page.Total)
	for _, row := range s.rows[start:end] {
		item, err := row.versionedItem()
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, item)
	}
	if end < page.Total {
		page.NextOffset = &end
	}
	return page, nil
}

func (s *mapPassageResult) validateDetail() error {
	if s.detail == nil {
		return pgx.ErrNoRows
	}
	current, err := s.detailRow.versionedItem()
	if err != nil {
		return err
	}
	if current.PassageRevision != s.req.PassageRevision {
		return ErrMapSearchChanged
	}
	return nil
}

// The identity survives edits between the two crossings. Bind a preview
// to the values and line splits that were visible when the row was served.
func (r *mapPassageRow) versionedItem() (model.MapPassageItem, error) {
	item := r.item
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(item); err != nil {
		return model.MapPassageItem{}, err
	}
	hash.Write(r.geometry[:])
	item.PassageRevision = hex.EncodeToString(hash.Sum(nil))
	return item, nil
}

func (s *mapPassageResult) compare(a, b *mapPassageRow) int {
	x, y := a.item, b.item
	var order int
	switch s.req.Sort {
	case "date":
		order = x.StartedAt.Compare(y.StartedAt)
	case "duration":
		order = cmp.Compare(x.DurationS, y.DurationS)
	case "distance":
		switch {
		case x.DistanceM != nil && y.DistanceM != nil:
			order = cmp.Compare(*x.DistanceM, *y.DistanceM)
		case x.DistanceM != nil:
			return -1
		case y.DistanceM != nil:
			return 1
		}
	}
	if s.req.Order == "desc" {
		order = -order
	}
	if order != 0 {
		return order
	}
	return cmp.Or(y.StartedAt.Compare(x.StartedAt), cmp.Compare(x.OutingID, y.OutingID), cmp.Compare(a.activityID, b.activityID), cmp.Compare(x.Occurrence, y.Occurrence))
}

// A changed line split matters even when all coordinates and metrics match.
// Hash lengths and exact coordinates without allocating a GeoJSON document.
func passageGeometryHash(ctx context.Context, lines [][][2]float64) ([32]byte, error) {
	h := sha256.New()
	var buf [16]byte
	var digest [32]byte
	for _, line := range lines {
		binary.LittleEndian.PutUint64(buf[:8], uint64(len(line)))
		h.Write(buf[:8])
		for _, p := range line {
			if err := ctx.Err(); err != nil {
				return digest, err
			}
			binary.LittleEndian.PutUint64(buf[:8], math.Float64bits(p[0]))
			binary.LittleEndian.PutUint64(buf[8:], math.Float64bits(p[1]))
			h.Write(buf[:])
		}
	}
	h.Sum(digest[:0])
	return digest, nil
}

func passageDetail(ctx context.Context, id, activityID string, lines [][][2]float64, incomplete bool) (*model.MapSearchDetail, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	box := [4]float64{180, 90, -180, -90}
	for _, line := range lines {
		for _, p := range line {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			box = [4]float64{min(box[0], p[0]), min(box[1], p[1]), max(box[2], p[0]), max(box[3], p[1])}
		}
	}
	geometry, err := json.Marshal(struct {
		Type        string         `json:"type"`
		Coordinates [][][2]float64 `json:"coordinates"`
	}{"MultiLineString", lines})
	if err != nil {
		return nil, err
	}
	return &model.MapSearchDetail{
		ID: id, BBox: box, Incomplete: incomplete,
		Lines: []model.MapLine{{TrackID: activityID, Geometry: geometry}},
	}, nil
}
