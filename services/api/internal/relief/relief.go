// Package relief draws the terrain of an area as a picture: hill shading, a tint
// by elevation and contour lines. The picture has the projection of the maps
// (Web Mercator), so that a track can be laid over it.
package relief

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// Limits of a View.
const (
	MaxSpanDegrees = 3
	MaxWidth       = 2000
	MaxHeight      = 1000
	minSide        = 16
	// maxLatitude is where the projection ends.
	maxLatitude = 85
)

const (
	// maxPosts bounds the values read for one picture, and with them the time
	// and memory of a large area.
	maxPosts = 2_000_000
	// A picture takes up to two seconds of computing.
	maxAtOnce         = 2
	maxWaiting        = 8
	maxWaitingPerUser = 2
	waitTimeout       = 8 * time.Second
	jpegQuality       = 82
	contentType       = "image/jpeg"
)

var (
	// ErrInvalidView is returned for a view beyond the limits.
	ErrInvalidView = errors.New("relief: invalid view")
	// ErrNoRelief is returned if the elevation model lacks more than half of the
	// picture.
	ErrNoRelief = errors.New("relief: no elevations for this view")
	// ErrBusy is returned if too many pictures are being drawn.
	ErrBusy = errors.New("relief: too many requests")
)

// Theme selects the colours.
type Theme int

// The themes of the app.
const (
	Light Theme = iota
	Dark
)

// View is what a picture shows.
type View struct {
	Bounds        dem.Bounds
	Width, Height int
	Theme         Theme
}

// Valid tells whether the view is within the limits.
func (v View) Valid() bool {
	b := v.Bounds
	// Written so that NaN fails as well.
	return b.West >= -180 && b.East <= 180 && b.South >= -maxLatitude && b.North <= maxLatitude &&
		b.West < b.East && b.South < b.North &&
		b.East-b.West <= MaxSpanDegrees && b.North-b.South <= MaxSpanDegrees &&
		v.Width >= minSide && v.Width <= MaxWidth && v.Height >= minSide && v.Height <= MaxHeight
}

// Elevations is the part of dem.Service that is needed here.
type Elevations interface {
	Window(ctx context.Context, bounds dem.Bounds, maxPosts int) (*dem.Window, error)
}

// Picture is a finished relief.
type Picture struct {
	Data        []byte
	ContentType string
}

// Renderer draws reliefs. It is safe for concurrent use.
type Renderer struct {
	elevations Elevations
	users      *gate.Gate[string]
	all        *gate.Gate[struct{}]
}

// NewRenderer returns a Renderer for the default elevation model.
func NewRenderer(elevations Elevations) *Renderer {
	return &Renderer{
		elevations: elevations,
		users:      gate.New[string](1, maxWaitingPerUser),
		all:        gate.New[struct{}](maxAtOnce, maxWaiting),
	}
}

// Render draws a view. A user gets one picture at a time and holds few places
// among those that wait. The error is one of this package, or that of ctx.
func (r *Renderer) Render(ctx context.Context, userID string, v View) (*Picture, error) {
	if !v.Valid() {
		return nil, ErrInvalidView
	}
	leave, err := r.admit(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer leave()

	// More than two posts per pixel add nothing to the picture.
	window, err := r.elevations.Window(ctx, v.Bounds, min(maxPosts, max(4*v.Width*v.Height, 10_000)))
	if errors.Is(err, dem.ErrNoCoverage) {
		return nil, ErrNoRelief
	}
	if err != nil {
		return nil, err
	}
	img, err := draw(ctx, window, v)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&stoppingWriter{ctx: ctx, to: &out}, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return &Picture{Data: out.Bytes(), ContentType: contentType}, nil
}

func (r *Renderer) admit(ctx context.Context, userID string) (leave func(), err error) {
	waiting, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	busy := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(ErrBusy, err)
	}
	leaveUser, err := r.users.Enter(waiting, userID)
	if err != nil {
		return nil, busy(err)
	}
	leaveAll, err := r.all.Enter(waiting, struct{}{})
	if err != nil {
		leaveUser()
		return nil, busy(err)
	}
	return func() { leaveAll(); leaveUser() }, nil
}

// stoppingWriter ends the encoding once nobody waits for the picture.
type stoppingWriter struct {
	ctx context.Context
	to  *bytes.Buffer
}

func (w *stoppingWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.to.Write(p)
}

func mercator(lat float64) float64 { return math.Asinh(math.Tan(lat * math.Pi / 180)) }

func latitude(mercatorY float64) float64 { return math.Atan(math.Sinh(mercatorY)) * 180 / math.Pi }

// draw computes the picture row by row. Between the posts it follows a cubic
// B-spline: its slope has no jumps, which would show as stripes in the shading.
func draw(ctx context.Context, w *dem.Window, v View) (*image.RGBA, error) {
	grid := newSurface(w, v)
	palette := newPalette(v.Theme, grid)
	img := image.NewRGBA(image.Rect(0, 0, v.Width, v.Height))
	top, bottom := mercator(v.Bounds.North), mercator(v.Bounds.South)
	pixelX := (v.Bounds.East - v.Bounds.West) / float64(v.Width)
	pixelY := (top - bottom) / float64(v.Height) * 180 / math.Pi

	// The size comes from the limit, not from the request.
	columns := make([]spline, 0, MaxWidth)
	for x := range v.Width {
		lon := v.Bounds.West + (float64(x)+0.5)/float64(v.Width)*(v.Bounds.East-v.Bounds.West)
		columns = append(columns, newSpline((lon-grid.west)/grid.step+edge))
	}
	missing := 0
	line, slope := make([]float32, grid.cols+2*edge), make([]float32, grid.cols+2*edge)
	for y := range v.Height {
		if y%16 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		lat := latitude(top + (float64(y)+0.5)/float64(v.Height)*(bottom-top))
		grid.blendRows(newSpline((grid.north-lat)/grid.step), line, slope)
		northing := grid.step * geo.MetersPerDegreeLat
		easting := northing * math.Cos(lat*math.Pi/180)
		// Web Mercator has the same local ground scale in both directions,
		// but the view may have a different projected span per pixel on each axis.
		perPixelX := pixelX / grid.step * easting
		perPixelY := pixelY / grid.step * easting
		for x, c := range columns {
			at := line[c.first : c.first+4 : c.first+4]
			down := slope[c.first : c.first+4 : c.first+4]
			height := at[0]*c.weight[0] + at[1]*c.weight[1] + at[2]*c.weight[2] + at[3]*c.weight[3]
			east := at[0]*c.slope[0] + at[1]*c.slope[1] + at[2]*c.slope[2] + at[3]*c.slope[3]
			south := down[0]*c.weight[0] + down[1]*c.weight[1] + down[2]*c.weight[2] + down[3]*c.weight[3]
			colour := palette.ground
			if height == height { // not NaN: all posts around have a value
				colour = palette.at(float64(height), float64(east)/easting, -float64(south)/northing, perPixelX, perPixelY)
			} else {
				missing++
			}
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = colour[0], colour[1], colour[2], 255
		}
	}
	if missing*2 > v.Width*v.Height {
		return nil, ErrNoRelief
	}
	return img, nil
}

// spline has the weights of the four posts around a position, for the value and
// for its change from one post to the next.
type spline struct {
	first         int
	weight, slope [4]float32
}

func newSpline(position float64) spline {
	at := math.Floor(position)
	t := float32(position - at)
	u := 1 - t
	return spline{
		first:  int(at) - 1,
		weight: [4]float32{u * u * u / 6, (3*t*t*t - 6*t*t + 4) / 6, (3*u*u*u - 6*u*u + 4) / 6, t * t * t / 6},
		slope:  [4]float32{-u * u / 2, (3*t*t - 4*t) / 2, (4*u - 3*u*u) / 2, t * t / 2},
	}
}

// edge is how many columns blendRows adds on both sides, with the values of the
// outermost ones: groups of posts can leave less room than the spline needs.
const edge = 4

// surface has the elevations with NaN for missing ones, which makes everything
// computed from them NaN as well.
type surface struct {
	north, west, step float64
	rows, cols        int
	meters            []float32
	low, high         float64
}

// newSurface takes over the posts. If several fall on a pixel, it takes the mean
// of groups of them: single ones would show as noise.
func newSurface(w *dem.Window, v View) *surface {
	perPixel := (v.Bounds.East - v.Bounds.West) / float64(v.Width) / w.Step
	group := max(1, int(math.Round(perPixel)))
	// The groups at the edge need whole neighbours for the spline.
	for group > 1 && (w.Rows/group < 8 || w.Cols/group < 8) {
		group--
	}
	s := &surface{
		north: w.North - float64(group-1)/2*w.Step,
		west:  w.West + float64(group-1)/2*w.Step,
		step:  w.Step * float64(group),
		rows:  w.Rows / group,
		cols:  w.Cols / group,
		low:   math.Inf(1), high: math.Inf(-1),
	}
	s.meters = make([]float32, s.rows*s.cols)
	for row := range s.rows {
		for col := range s.cols {
			mean := groupMean(w, row*group, col*group, group)
			if !math.IsNaN(mean) {
				s.low, s.high = min(s.low, mean), max(s.high, mean)
			}
			s.meters[row*s.cols+col] = float32(mean)
		}
	}
	return s
}

// groupMean returns the mean of a square of posts, or NaN if at least half of
// them are missing.
func groupMean(w *dem.Window, top, left, group int) float64 {
	sum, known := 0, 0
	for r := top; r < top+group; r++ {
		for _, value := range w.Meters[r*w.Cols+left : r*w.Cols+left+group] {
			if value != dem.VoidPost {
				sum += int(value)
				known++
			}
		}
	}
	if known*2 <= group*group {
		return math.NaN()
	}
	return float64(sum) / float64(known)
}

// row returns a row of posts, at the edge the nearest one.
func (s *surface) row(i int) []float32 {
	i = min(max(i, 0), s.rows-1)
	return s.meters[i*s.cols : (i+1)*s.cols]
}

// blendRows computes the values and the southward slope of all columns.
func (s *surface) blendRows(c spline, line, slope []float32) {
	a, b, d, e := s.row(c.first), s.row(c.first+1), s.row(c.first+2), s.row(c.first+3)
	for at := range line {
		i := min(max(at-edge, 0), s.cols-1)
		line[at] = a[i]*c.weight[0] + b[i]*c.weight[1] + d[i]*c.weight[2] + e[i]*c.weight[3]
		slope[at] = a[i]*c.slope[0] + b[i]*c.slope[1] + d[i]*c.slope[2] + e[i]*c.slope[3]
	}
}
