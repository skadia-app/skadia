package routing

import (
	"encoding/json"
	"errors"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrGPXOriginal    = errors.New("original GPX sections must be unchanged and in travel order")
	ErrGPXReplacement = errors.New("replacing original GPX sections requires confirmation")
)

type filePoint struct {
	place  orb.Point
	height float64
	known  bool
}
type fileEdge struct{ from, to filePoint }

func originalEdges(s model.RouteSegment) ([]fileEdge, error) {
	if s.Geometry == nil {
		return nil, ErrGPXOriginal
	}
	var profile []ElevationPoint
	if json.Unmarshal(s.ElevationProfile, &profile) != nil || len(profile) < 2 || len(profile) != len(s.Geometry.Coordinates) {
		return nil, ErrGPXOriginal
	}
	edges := make([]fileEdge, 0, len(profile)-1)
	var prev filePoint
	for i, c := range s.Geometry.Coordinates {
		if len(c) != 2 {
			return nil, ErrGPXOriginal
		}
		point := filePoint{place: canonicalPoint(orb.Point(c))}
		if ele := profile[i].EleM; ele != nil {
			point.height, point.known = *ele, true
		}
		if i > 0 {
			edges = append(edges, fileEdge{prev, point})
		}
		prev = point
	}
	return edges, nil
}

// Match in linear time even if a loop traverses the same edges many times.
func matchEdges(source, part []fileEdge) int {
	prefix := make([]int, len(part))
	advance := func(n int, edge fileEdge) int {
		for n > 0 && part[n] != edge {
			n = prefix[n-1]
		}
		if part[n] == edge {
			n++
		}
		return n
	}
	for i := 1; i < len(part); i++ {
		prefix[i] = advance(prefix[i-1], part[i])
	}
	n := 0
	for i, e := range source {
		n = advance(n, e)
		if n == len(part) {
			return i + 1
		}
	}
	return -1
}

// CheckOriginals consumes each saved edge at most once. Consecutive original
// legs can be split and joined, but a calculated leg is a hard boundary.
func CheckOriginals(before, after []model.RouteSegment, replace bool) error {
	var source []fileEdge
	count := 0
	for _, s := range before {
		if !s.GPXOriginal {
			source = append(source, fileEdge{})
			continue
		}
		part, err := originalEdges(s)
		if err != nil {
			return err
		}
		count += len(part)
		source = append(source, part...)
	}
	for _, s := range after {
		if !s.GPXOriginal {
			continue
		}
		part, err := originalEdges(s)
		if err != nil {
			return err
		}
		end := matchEdges(source, part)
		if end < 0 {
			return ErrGPXOriginal
		}
		source = source[end:]
		count -= len(part)
	}
	if count != 0 && !replace {
		return ErrGPXReplacement
	}
	return nil
}

// VisitPoints emits shared boundaries twice, with the same height on each
// side. File samples use their vertex index, never distance interpolation.
func (path *GPXPath) VisitPoints(visit func(leg int, point orb.Point, height *float64, estimated bool)) {
	start := 0
	for i, l := range path.Legs {
		end := start + len(l.profile) - 1
		// Interpolate on the joined axis so a file sample at either end
		// also governs the neighboring interval of a calculated leg.
		profile := path.Profile[start : end+1]
		scale := l.profile[len(l.profile)-1].DistM / l.axis[len(l.axis)-1]
		for j, point := range l.Line {
			var height *float64
			switch {
			case l.original:
				height = profile[j].EleM
			case j == 0:
				height = profile[0].EleM
			case j == len(l.Line)-1:
				height = profile[len(profile)-1].EleM
			default:
				d := profile[0].DistM + l.axis[j]*scale
				if h, ok := SampleProfileAt(profile, d); ok {
					height = &h
				}
			}
			visit(i, point, height, l.mode == "offroad")
		}
		start = end
	}
}
