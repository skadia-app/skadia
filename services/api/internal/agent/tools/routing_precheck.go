package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Limits every routing diagnosis and planning tool shares.
const (
	// maxRoutePoints counts every point of a call: references, coordinates,
	// start and end.
	maxRoutePoints = 25
	// maxRouteCells is the number of different 1° cells one call may check.
	maxRouteCells = 64
	// routeFramePadDeg is the margin around points.
	routeFramePadDeg = 0.02
	// maxRouteExamples bounds the examples per cause.
	maxRouteExamples = 3
)

// routeBlock says why a route cannot be planned as asked and what to do
// next. Reason and next step are fixed codes and the details hold only
// public values, so a block may go to the model, to the card and into a
// replay as it is.
type routeBlock struct {
	reason   string
	nextStep string
	details  map[string]any
}

const routeStatusBlocked = "blocked"

func (b *routeBlock) result() map[string]any {
	out := map[string]any{"status": routeStatusBlocked, "reason": b.reason, "next_step": b.nextStep}
	maps.Copy(out, b.details)
	return out
}

// routeCell is a 1° cell, named by its south-west corner.
type routeCell struct{ lat, lng int }

// segment returns the 5° routing segment that contains the cell.
func (c routeCell) segment() string { return osm.BRouterTileForCell(c.lng, c.lat) }

func (c routeCell) graphTile() uint32 {
	return graphpkg.TileIDFromCoord(float64(c.lat)+0.5, float64(c.lng)+0.5)
}

// routeCells returns the different cells of all frames. A frame includes the
// cells of both its edges. Nothing is listed beyond the limit.
func routeCells(frames []routeBBox) ([]routeCell, *routeBlock) {
	seen := map[routeCell]bool{}
	cells := []routeCell{}
	for _, f := range frames {
		if !validBBox(f) || f.MaxLat >= 90 || f.MaxLng >= 180 {
			return nil, &routeBlock{reason: "area_not_checkable", nextStep: "choose_other_points"}
		}
		for lat := int(math.Floor(f.MinLat)); lat <= int(math.Floor(f.MaxLat)); lat++ {
			for lng := int(math.Floor(f.MinLng)); lng <= int(math.Floor(f.MaxLng)); lng++ {
				c := routeCell{lat: lat, lng: lng}
				if seen[c] {
					continue
				}
				if len(cells) == maxRouteCells {
					return nil, &routeBlock{reason: "area_too_large", nextStep: "narrow_the_area", details: map[string]any{"max_cells": maxRouteCells}}
				}
				seen[c] = true
				cells = append(cells, c)
			}
		}
	}
	return cells, nil
}

// pointsFrame returns the padded extent of the points. It leaves the grid
// near a pole or the date line, and when it would cross the date line.
func pointsFrame(points ...routeResolverRef) routeBBox {
	b := routeBBox{MinLat: math.Inf(1), MinLng: math.Inf(1), MaxLat: math.Inf(-1), MaxLng: math.Inf(-1)}
	for _, p := range points {
		lng := p.Lng
		if lng == 180 {
			lng = -180
		}
		b.MinLat, b.MaxLat = min(b.MinLat, p.Lat), max(b.MaxLat, p.Lat)
		b.MinLng, b.MaxLng = min(b.MinLng, lng), max(b.MaxLng, lng)
	}
	if b.MaxLng-b.MinLng > 180 {
		return routeBBox{MinLat: b.MinLat, MinLng: -181, MaxLat: b.MaxLat, MaxLng: 181}
	}
	return routeBBox{
		MinLat: b.MinLat - routeFramePadDeg, MinLng: b.MinLng - routeFramePadDeg,
		MaxLat: b.MaxLat + routeFramePadDeg, MaxLng: b.MaxLng + routeFramePadDeg,
	}
}

func legFrames(points []routeResolverRef) []routeBBox {
	frames := make([]routeBBox, 0, len(points)-1)
	for i := range len(points) - 1 {
		frames = append(frames, pointsFrame(points[i], points[i+1]))
	}
	return frames
}

// longLegBlock reports legs beyond the configured straight-line limit.
func longLegBlock(points []routeResolverRef) *routeBlock {
	limit := float64(maxDirectRouteLegM())
	longest, needed := 0.0, 0
	for i := range len(points) - 1 {
		d := legDistance(points[i], points[i+1])
		longest = max(longest, d)
		needed += waypointsForLeg(d, limit)
	}
	if needed == 0 {
		return nil
	}
	return &routeBlock{reason: "leg_too_long", nextStep: "ask_for_waypoints", details: map[string]any{
		"max_leg_m": longest, "max_direct_leg_m": limit, "suggested_waypoint_count": needed,
	}}
}

func legDistance(from, to routeResolverRef) float64 {
	return geo.DistanceHaversine(from.Lat, from.Lng, to.Lat, to.Lng)
}

func waypointsForLeg(distance, limit float64) int {
	if distance <= limit {
		return 0
	}
	return int(math.Ceil(distance/limit)) - 1
}

// placePointBlock refuses references whose coordinates are no place to go
// to: one point on a line or an area, or an object of unknown geometry.
// Coordinates given as numbers carry no origin and pass.
func placePointBlock(points []routeResolverRef) *routeBlock {
	for i, p := range points {
		switch {
		case p.isOrientation():
			return &routeBlock{reason: "orientation_point", nextStep: "ask_for_an_access_point", details: map[string]any{"point": i + 1}}
		case p.GeometryKind != geosearch.GeometryPoint:
			return &routeBlock{reason: "unclear_place", nextStep: "resolve_the_place_again", details: map[string]any{"point": i + 1}}
		}
	}
	return nil
}

// routeFiles reads the local files of the routing data. Tests replace it to
// count the reads.
type routeFiles struct {
	size          func(path string) (int64, error)
	lookupVersion func(profilesDir string) (int, error)
	checkSegment  func(path string, version int) error
}

func routeFilesFor(deps *Deps) routeFiles {
	if deps != nil && deps.routeFiles != nil {
		return *deps.routeFiles
	}
	return routeFiles{
		size: func(path string) (int64, error) {
			info, err := os.Stat(path)
			if err != nil {
				return 0, err
			}
			return info.Size(), nil
		},
		lookupVersion: osm.ReadLookupVersion,
		checkSegment:  osm.CheckSegmentFile,
	}
}

// cellFindings is what a check of local files found.
type cellFindings struct {
	checked      int
	missing      []string
	incompatible []string
	unreadable   []string
	// versionOpen says that the format of present files could not be checked.
	versionOpen bool
}

func (f *cellFindings) add(label string, err error) {
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		f.missing = append(f.missing, label)
	default:
		f.unreadable = append(f.unreadable, label)
	}
}

func (f cellFindings) complete() bool {
	return f.checked > 0 && len(f.missing)+len(f.incompatible)+len(f.unreadable) == 0
}

// summary is the public form: counts and a few examples, no directories.
func (f cellFindings) summary() map[string]any {
	status := "present"
	switch {
	case f.checked == 0:
		status = "not_checked"
	case !f.complete():
		status = "incomplete"
	case f.versionOpen:
		status = "present_version_unchecked"
	}
	out := map[string]any{"status": status, "checked": f.checked}
	f.addCauses(out)
	return out
}

func (f cellFindings) addCauses(out map[string]any) {
	for _, cause := range []struct {
		key   string
		cells []string
	}{{"missing", f.missing}, {"incompatible", f.incompatible}, {"unreadable", f.unreadable}} {
		if n := len(cause.cells); n > 0 {
			entry := map[string]any{"count": n, "examples": cause.cells[:min(n, maxRouteExamples)]}
			if n > maxRouteExamples {
				entry["more"] = true
			}
			out[cause.key] = entry
		}
	}
}

// presentFile returns nil for a non-empty file and fs.ErrNotExist for an
// absent or empty one.
func (r routeFiles) presentFile(path string) error {
	size, err := r.size(path)
	if err == nil && size == 0 {
		return fs.ErrNotExist
	}
	return err
}

// checkSegments checks each segment of the cells once. Without a readable
// version basis it can only tell whether the files are there.
func checkSegments(ctx context.Context, deps *Deps, cells []routeCell) (cellFindings, error) {
	files := routeFilesFor(deps)
	var f cellFindings
	if err := ctx.Err(); err != nil {
		return f, err
	}
	version, versionErr := files.lookupVersion(configuredDir(depsValue(deps, "brouter_profiles"), "BROUTER_PROFILES_DIR", "/data/brouter/profiles"))
	f.versionOpen = versionErr != nil
	dir := configuredDir(depsValue(deps, "brouter_segments"), "BROUTER_SEGMENTS_DIR", "/data/brouter/segments")
	seen := map[string]bool{}
	for _, c := range cells {
		segment := c.segment()
		if seen[segment] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return f, err
		}
		seen[segment] = true
		f.checked++
		path := filepath.Join(dir, segment+".rd5")
		if err := files.presentFile(path); err != nil {
			f.add(segment, err)
			continue
		}
		if f.versionOpen {
			continue
		}
		if err := ctx.Err(); err != nil {
			return f, err
		}
		err := files.checkSegment(path, version)
		if _, other := errors.AsType[*osm.SegmentVersionError](err); other {
			f.incompatible = append(f.incompatible, segment)
			continue
		}
		f.add(segment, err)
	}
	return f, nil
}

func checkGraphTiles(ctx context.Context, deps *Deps, cells []routeCell) (cellFindings, error) {
	files := routeFilesFor(deps)
	dir := configuredRoutingTilesDir(deps)
	var f cellFindings
	for _, c := range cells {
		if err := ctx.Err(); err != nil {
			return f, err
		}
		f.checked++
		f.add(graphTileLabel(c.graphTile()), files.presentFile(graphpkg.TileFilePath(dir, c.graphTile())))
	}
	return f, nil
}

func checkElevationCells(ctx context.Context, deps *Deps, cells []routeCell) (cellFindings, error) {
	files := routeFilesFor(deps)
	dirs := dem.HGTDirsForConfig(configuredDir(depsValue(deps, "dem"), "DEM_DATA_DIR", "/data/dem"))
	var f cellFindings
	for _, c := range cells {
		name := dem.HGTCell{Lat: c.lat, Lon: c.lng}.FileName()
		cellErr := error(fs.ErrNotExist)
		for _, dir := range dirs {
			if err := ctx.Err(); err != nil {
				return f, err
			}
			err := files.presentFile(filepath.Join(dir, name))
			if err == nil {
				cellErr = nil
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				cellErr = err
			}
		}
		f.checked++
		f.add(strings.TrimSuffix(name, ".hgt"), cellErr)
	}
	return f, nil
}

// checkCoverageLayers checks the overview layers. A cell counts once per
// cause, whatever number of layers lack it; the second result names the
// layers with a gap.
func checkCoverageLayers(ctx context.Context, deps *Deps, cells []routeCell) (cellFindings, []string, error) {
	files := routeFilesFor(deps)
	base := configuredCoverageBaseDir(deps)
	var f cellFindings
	gaps := []string{}
	for _, c := range cells {
		var layers cellFindings
		label := graphTileLabel(c.graphTile())
		for _, layer := range coverage.OverviewLayers {
			if err := ctx.Err(); err != nil {
				return f, gaps, err
			}
			err := files.presentFile(filepath.Join(base, layer, label+".bin"))
			layers.add(label, err)
			if err != nil && !slices.Contains(gaps, layer) {
				gaps = append(gaps, layer)
			}
		}
		f.checked++
		if len(layers.missing) > 0 {
			f.missing = append(f.missing, label)
		}
		if len(layers.unreadable) > 0 {
			f.unreadable = append(f.unreadable, label)
		}
	}
	return f, gaps, nil
}

// segmentBlock is the rule for the direct tools: every segment has to be
// there and of the right format. An unchecked format does not block.
func segmentBlock(f cellFindings) *routeBlock {
	b := &routeBlock{details: map[string]any{}}
	switch {
	case len(f.missing) > 0:
		b.reason, b.nextStep = "missing_segments", "ask_admin_for_routing_data"
	case len(f.incompatible) > 0:
		b.reason, b.nextStep = "incompatible_segments", "ask_admin_to_renew_routing_data"
	case len(f.unreadable) > 0:
		b.reason, b.nextStep = "unreadable_segments", "ask_admin_to_check_routing_data"
	default:
		return nil
	}
	f.addCauses(b.details)
	return b
}

func graphBlock(f cellFindings) *routeBlock {
	if f.complete() {
		return nil
	}
	b := &routeBlock{reason: "missing_route_graph", nextStep: "ask_admin_for_route_graph", details: map[string]any{}}
	f.addCauses(b.details)
	return b
}

// Values of the version check of direct previews and diagnoses.
const (
	versionCheckOK   = "ok"
	versionCheckOpen = "open"
)

func (f cellFindings) versionCheck() string {
	if f.versionOpen {
		return versionCheckOpen
	}
	return versionCheckOK
}

func configuredDir(value, envName, fallback string) string {
	dir := strings.TrimSpace(value)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv(envName))
	}
	if dir == "" {
		dir = fallback
	}
	return dir
}

func depsValue(deps *Deps, name string) string {
	if deps == nil {
		return ""
	}
	switch name {
	case "brouter_segments":
		return deps.BRouterSegmentsDir
	case "brouter_profiles":
		return deps.BRouterProfilesDir
	case "dem":
		return deps.DEMDataDir
	default:
		return ""
	}
}

func configuredRoutingTilesDir(deps *Deps) string {
	if deps != nil {
		if dir := strings.TrimSpace(deps.RoutingTilesDir); dir != "" {
			return dir
		}
		if graphPath := strings.TrimSpace(deps.RoutingGraphPath); graphPath != "" {
			return filepath.Join(filepath.Dir(graphPath), "tiles")
		}
	}
	if dir := strings.TrimSpace(os.Getenv("ROUTING_TILES_DIR")); dir != "" {
		return dir
	}
	if graphPath := strings.TrimSpace(os.Getenv("ROUTING_GRAPH_PATH")); graphPath != "" {
		return filepath.Join(filepath.Dir(graphPath), "tiles")
	}
	return "/data/routing/tiles"
}

func configuredCoverageBaseDir(deps *Deps) string {
	if deps != nil {
		if dir := strings.TrimSpace(deps.CoverageBaseDir); dir != "" {
			return dir
		}
		if graphPath := strings.TrimSpace(deps.RoutingGraphPath); graphPath != "" {
			return filepath.Join(filepath.Dir(graphPath), "coverage")
		}
	}
	if dir := strings.TrimSpace(os.Getenv("COVERAGE_BASE_DIR")); dir != "" {
		return dir
	}
	if graphPath := strings.TrimSpace(os.Getenv("ROUTING_GRAPH_PATH")); graphPath != "" {
		return filepath.Join(filepath.Dir(graphPath), "coverage")
	}
	return "/data/routing/coverage"
}

func graphTileLabel(tileID uint32) string {
	lat, lng := graphpkg.TileLatLon(tileID)
	return fmt.Sprintf("%d_%d", lat, lng)
}
