package dem

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
)

// VoidPost marks a post of a Window without a value.
const VoidPost int16 = -32768

// windowBlockRows is how many rows a Window is read in at a time. Between two
// blocks the context is checked and Close gets its turn.
const windowBlockRows = 32

// ErrInvalidWindow is returned for bounds that are no area of the earth.
var ErrInvalidWindow = errors.New("dem: invalid window")

// Bounds is an area in degrees that does not cross the 180th meridian.
type Bounds struct {
	West, South, East, North float64
}

func (b Bounds) valid() bool {
	// Written so that NaN fails as well.
	return b.West >= -180 && b.East <= 180 && b.South >= -90 && b.North <= 90 && b.West < b.East && b.South < b.North
}

// Window holds the elevations of an area at the posts of the default model.
// Unlike ElevationAt it tells where the values were measured, so that a caller
// can interpolate between them.
type Window struct {
	// North and West are the position of the first post, Step is the distance
	// between two rows and between two columns, all in degrees.
	North, West, Step float64
	Rows, Cols        int
	// Meters has the rows from north to south, each from west to east.
	Meters []int16
}

// The posts a Window has on each side beyond bounds. East and south of a cell the
// first of them can already belong to the next one.
const (
	windowMargin     = 2
	windowMarginNext = windowMargin + 1
)

// Window reads the posts of the default model that cover bounds, with at least
// two more on each side. If those are more than maxPosts, it reads every second,
// third and so on in both directions. It returns ErrNoCoverage if the model has
// no cell there. The finer models are not used, because an area they cover in
// part would show the edge between two models.
func (s *Service) Window(ctx context.Context, bounds Bounds, maxPosts int) (*Window, error) {
	if !bounds.valid() || maxPosts <= 0 {
		return nil, ErrInvalidWindow
	}
	dir := slices.IndexFunc(s.hgtDirs, func(dir string) bool { return filepath.Base(dir) == SourceGLO30 })
	if dir < 0 {
		return nil, ErrNoCoverage
	}
	r := windowReader{service: s, dirs: s.hgtDirs[dir : dir+1], grids: map[HGTCell]*HGTGrid{}}
	if err := r.open(ctx, HGTCellsForBBox([4]float64{bounds.South, bounds.West, bounds.North, bounds.East})); err != nil {
		return nil, err
	}
	perDegree := 0
	for _, g := range r.grids {
		if g != nil {
			perDegree = max(perDegree, g.rows-1)
		}
	}
	if perDegree == 0 {
		return nil, ErrNoCoverage
	}

	// Posts are counted from the equator and from Greenwich. The first one is a
	// multiple of stride, so that moving the bounds does not change the choice.
	span := func(low, high float64, stride int) (first, last int) {
		each := float64(perDegree) / float64(stride)
		return int(math.Floor(low*each)) - windowMargin, int(math.Ceil(high*each)) + windowMargin
	}
	stride := 1
	var west, east, south, north int
	for ; ; stride++ {
		west, east = span(bounds.West, bounds.East, stride)
		south, north = span(bounds.South, bounds.North, stride)
		if (east-west+1)*(north-south+1) <= maxPosts {
			break
		}
		if stride > 4*perDegree {
			return nil, ErrInvalidWindow // maxPosts is below the margin alone
		}
	}
	w := &Window{
		North: float64(north*stride) / float64(perDegree),
		West:  float64(west*stride) / float64(perDegree),
		Step:  float64(stride) / float64(perDegree),
		Rows:  north - south + 1,
		Cols:  east - west + 1,
	}
	w.Meters = make([]int16, w.Rows*w.Cols)
	r.perDegree = perDegree
	// Rows count down from the north, as in the files.
	rows, cols := axisPosts(-north*stride, stride, w.Rows, perDegree), axisPosts(west*stride, stride, w.Cols, perDegree)
	if err := r.open(ctx, cellsOf(rows, cols)); err != nil {
		return nil, err
	}
	for from := 0; from < w.Rows; from += windowBlockRows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := r.readRows(w, rows, cols, from, min(from+windowBlockRows, w.Rows)); err != nil {
			return nil, err
		}
	}
	w.fillMargin()
	return w, nil
}

// axisPost tells between which two values of the files a post lies, along the
// rows or along the columns.
type axisPost struct {
	cell, index [2]int
	// second is the weight of the second value.
	second float32
}

// axisPosts returns the places of count posts from first on, every stride.
//
// The model has perDegree values per degree, a file has one more. The download
// (see downloadCell) stretches the first to the second, so that value i of a file
// lies at post (i+0.5)*perDegree/(perDegree+1)-0.5: at the beginning of the cell
// that is i, at its end i-1. Taking value i for post i would leave a step at every
// full degree. The last value lies less than a post before the next cell. It is
// not used, because some files have only zeros there; the post beside it is the
// mean of its neighbours.
//
// From 50 degrees of latitude towards the poles the model has fewer columns than
// that. There the posts are off to the east or west by a fraction of a post, which
// grows with the latitude.
func axisPosts(first, stride, count, perDegree int) []axisPost {
	posts := make([]axisPost, count)
	for i := range posts {
		cell, post := floorDivMod(first+i*stride, perDegree)
		posts[i] = axisPost{cell: [2]int{cell, cell}, index: [2]int{post, post + 1}, second: (float32(post) + 0.5) / float32(perDegree)}
		if post == perDegree-1 {
			posts[i] = axisPost{cell: [2]int{cell, cell + 1}, index: [2]int{post, 0}, second: 0.5}
		}
	}
	return posts
}

func windowCell(row, col int) HGTCell { return HGTCell{Lat: -row - 1, Lon: col} }

// cellsOf returns the cells in which the posts of rows and cols lie.
func cellsOf(rows, cols []axisPost) []HGTCell {
	var cells []HGTCell
	for row := rows[0].cell[0]; row <= rows[len(rows)-1].cell[1]; row++ {
		for col := cols[0].cell[0]; col <= cols[len(cols)-1].cell[1]; col++ {
			cells = append(cells, windowCell(row, col))
		}
	}
	return cells
}

type windowReader struct {
	service   *Service
	dirs      []string
	perDegree int
	// grids has nil for a cell without a file or with an unreadable one.
	grids map[HGTCell]*HGTGrid
}

var errClosed = errors.New("dem: service is closed")

func (r *windowReader) open(ctx context.Context, cells []HGTCell) error {
	for _, cell := range cells {
		if _, ok := r.grids[cell]; ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := func() error {
			r.service.closeMu.RLock()
			defer r.service.closeMu.RUnlock()
			if r.service.closed.Load() {
				return errClosed
			}
			name := cellNameFor(float64(cell.Lat), float64(cell.Lon))
			g, err := r.service.openCell(SourceGLO30+"/"+name, name, r.dirs)
			if err != nil {
				g = nil // like ElevationBatch: no values, and openCell reports it
			}
			r.grids[cell] = g
			return nil
		}(); err != nil {
			return err
		}
	}
	return nil
}

// readRows fills the rows from up to to, holding off Close meanwhile.
func (r *windowReader) readRows(w *Window, rows, cols []axisPost, from, to int) error {
	r.service.closeMu.RLock()
	defer r.service.closeMu.RUnlock()
	if r.service.closed.Load() {
		return errClosed
	}
	// The grids of the two rows around a post, each for the two columns.
	var grids [2][2]*HGTGrid
	for row := from; row < to; row++ {
		down := &rows[row]
		line := w.Meters[row*w.Cols : (row+1)*w.Cols]
		var at [2]int
		for col := range line {
			right := &cols[col]
			if col == 0 || right.cell != at {
				at = right.cell
				for i := range 2 {
					for j := range 2 {
						grids[i][j] = r.grids[windowCell(down.cell[i], right.cell[j])]
					}
				}
			}
			line[col] = r.blend(&grids, down, right)
		}
	}
	return nil
}

// blend returns the value of a post from the four around it. If one is missing,
// the others count, as long as they have half of the weight.
func (r *windowReader) blend(grids *[2][2]*HGTGrid, down, right *axisPost) int16 {
	// Nearly always all four are in one cell and have a value.
	if g := grids[0][0]; g != nil && g == grids[1][1] && g.rows-1 == r.perDegree {
		upper, lower := (down.index[0]*g.cols+right.index[0])*2, (down.index[1]*g.cols+right.index[0])*2
		a, b := postPair(g.data[upper : upper+4])
		c, d := postPair(g.data[lower : lower+4])
		if min(a, b, c, d) != VoidPost {
			top := float32(a) + (float32(b)-float32(a))*right.second
			bottom := float32(c) + (float32(d)-float32(c))*right.second
			return roundPost(top + (bottom-top)*down.second)
		}
	}
	var sum, known float32
	for i, vertical := range [2]float32{1 - down.second, down.second} {
		for j, horizontal := range [2]float32{1 - right.second, right.second} {
			if grids[i][j] == nil {
				continue
			}
			if v := grids[i][j].valueAt(down.index[i], right.index[j], r.perDegree); v != VoidPost {
				sum += float32(v) * vertical * horizontal
				known += vertical * horizontal
			}
		}
	}
	if known < 0.5 {
		return VoidPost
	}
	return roundPost(sum / known)
}

func roundPost(meters float32) int16 { return int16(math.Floor(float64(meters) + 0.5)) }

// postPair decodes two neighbouring values of a row.
func postPair(b []byte) (first, second int16) {
	return int16(b[0])<<8 | int16(b[1]), int16(b[2])<<8 | int16(b[3])
}

// fillMargin repeats the outermost values of the area in posts beyond it that
// have none: they only help to interpolate up to the edge of the area.
func (w *Window) fillMargin() {
	repeat := func(at, from int) {
		if w.Meters[at] == VoidPost {
			w.Meters[at] = w.Meters[from]
		}
	}
	for row := range w.Rows {
		line := row * w.Cols
		for i := windowMargin - 1; i >= 0; i-- {
			repeat(line+i, line+i+1)
		}
		for i := w.Cols - windowMarginNext; i < w.Cols; i++ {
			repeat(line+i, line+i-1)
		}
	}
	for col := range w.Cols {
		for i := windowMargin - 1; i >= 0; i-- {
			repeat(i*w.Cols+col, (i+1)*w.Cols+col)
		}
		for i := w.Rows - windowMarginNext; i < w.Rows; i++ {
			repeat(i*w.Cols+col, (i-1)*w.Cols+col)
		}
	}
}

// valueAt returns a value of the file in meters, but not its last row or
// column. The place is given for a file with perDegree+1 values. It fills small
// gaps like ElevationAt, which can reach those two.
func (g *HGTGrid) valueAt(row, col, perDegree int) int16 {
	if own := g.rows - 1; own != perDegree {
		row = min((row*own+perDegree/2)/perDegree, own-1)
		col = min((col*own+perDegree/2)/perDegree, own-1)
	}
	v := g.rawAt(row, col)
	if v == VoidPost {
		if filled := g.interpolateVoid(row, col); filled != NoData {
			return int16(filled / 10)
		}
	}
	return v
}

func floorDivMod(a, b int) (div, mod int) {
	div, mod = a/b, a%b
	if mod < 0 {
		div, mod = div-1, mod+b
	}
	return div, mod
}
