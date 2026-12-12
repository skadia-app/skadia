package main

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Region classes (the values of osm.RegionClass).
const (
	classCountry     = "country"
	classTerritory   = "territory"
	classSubdivision = "subdivision"
	classCollection  = "collection"
	classContinent   = "continent"
)

// collectionIDs are groupings that overlap other entries (rule 1).
var collectionIDs = []string{
	"alps", "britain-and-ireland", "dach", "great-britain", "sea",
	"south-africa-and-lesotho", "us-midwest", "us-northeast", "us-pacific",
	"us-south", "us-west",
}

// territoryIDs are entries without an ISO code in the index that do not
// overlap a country entry (rule 3).
var territoryIDs = []string{
	"american-oceania", "azores", "canary-islands", "comores",
	"guernsey-jersey", "ile-de-clipperton", "isle-of-man", "kosovo",
}

// isoOverrides replaces the ISO codes the index gives an entry, before the
// entry is classified. An entry with no ISO code of its own gets nil and must
// then be listed in territoryIDs (or match another class rule).
//
// ile-de-clipperton: the index gives it PF, the code of French Polynesia,
// which has its own entry. Clipperton has no ISO 3166-1 alpha-2 code (it is
// FR-CP in ISO 3166-2:FR), so it carries none; its country comes from the
// boundaries at a point, like the other territories.
var isoOverrides = map[string][]string{
	"ile-de-clipperton": nil,
}

// applyISOOverrides sets the overridden ISO codes and returns the overrides
// whose entry is not in the index (reported; such a line can go).
func applyISOOverrides(entries []*upstream) []string {
	found := map[string]bool{}
	for _, e := range entries {
		if iso, ok := isoOverrides[e.ID]; ok {
			e.ISO = slices.Clone(iso)
			found[e.ID] = true
		}
	}
	var unused []string
	for id := range isoOverrides {
		if !found[id] {
			unused = append(unused, id)
		}
	}
	sort.Strings(unused)
	return unused
}

// enclavePairs are sibling subdivisions where one lies inside the other
// (the outer polygon has no hole for it): {inner, outer}.
var enclavePairs = [][2]string{
	{"berlin", "brandenburg"},
	{"bremen", "niedersachsen"},
	{"praha", "stredocesky"},
	{"act", "new-south-wales"},
	{"beijing", "hebei"},
	{"tianjin", "hebei"},
	{"hong-kong", "guangdong"},
	{"macau", "guangdong"},
}

// groupingShare is the share of a sibling's polygon another subdivision must
// cover to count as an unlisted grouping.
const groupingShare = 0.95

var idPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// indexFile is the part of the upstream index the generator reads.
type indexFile struct {
	Features []indexFeature `json:"features"`
}

type indexFeature struct {
	Properties struct {
		ID     string   `json:"id"`
		Name   string   `json:"name"`
		Parent string   `json:"parent"`
		ISO    []string `json:"iso3166-1:alpha2"`
		URLs   struct {
			PBF     string `json:"pbf"`
			Updates string `json:"updates"`
		} `json:"urls"`
	} `json:"properties"`
	Geometry *struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	} `json:"geometry"`
}

// upstream is a parsed index entry.
type upstream struct {
	ID         string // generated id
	UpstreamID string
	Name       string
	Parent     string // generated id of the parent ("" = top level)
	ISO        []string
	PBFURL     string
	UpdatesURL string
	Geometry   multiPolygon
	Class      string
}

// catalogEntry is one entry of a catalogue file. internal/osm/catalog.go
// reads the same shape.
type catalogEntry struct {
	ID            string          `json:"id"`
	UpstreamID    string          `json:"upstream_id,omitempty"`
	Name          string          `json:"name"`
	Label         string          `json:"label"`
	Parent        string          `json:"parent,omitempty"`
	Continent     string          `json:"continent"`
	Class         string          `json:"class"`
	ISO           []string        `json:"iso,omitempty"`
	PBFURL        string          `json:"pbf_url"`
	UpdatesURL    string          `json:"updates_url,omitempty"`
	BBox          bbox            `json:"bbox"`
	SizeMB        int             `json:"size_mb,omitempty"`
	SourceMissing bool            `json:"source_missing,omitempty"`
	Polygon       json.RawMessage `json:"polygon,omitempty"`
}

// report collects what the generator dropped or adjusted.
type report struct {
	Classes       map[string]int
	DroppedRings  map[string]int
	RetriedRings  map[string]int    // rings simplified at a smaller tolerance to stay simple
	NestedShells  map[string]int    // polygons dropped because they lie inside another of the entry
	Antimeridian  map[string][]bbox // id -> parts left out of the bbox
	PolarCaps     []string          // entries whose single part spans all longitudes
	NotOffered    []string          // upstream ids replaced by a legacy id
	SourceMissing []string
	// UnusedOverrides are ISO overrides whose entry is not in the index.
	UnusedOverrides []string
}

// Upstream sometimes separates a local name and a translation with a
// line break. Keep both as searchable text, including in retained entries.
var nameTag = regexp.MustCompile(`</?[A-Za-z][^>]*>`)

func plainName(name string) string {
	return strings.Join(strings.Fields(nameTag.ReplaceAllString(html.UnescapeString(name), " ")), " ")
}

// parseIndex reads the index entries and derives the ids. It fails on an
// invalid id, an id starting with "area-", an id collision and an entry
// without pbf URL or geometry.
func parseIndex(data []byte) ([]*upstream, error) {
	var f indexFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}
	if len(f.Features) == 0 {
		return nil, fmt.Errorf("index has no entries")
	}
	out := make([]*upstream, 0, len(f.Features))
	seen := map[string]string{}
	for _, ft := range f.Features {
		p := ft.Properties
		id := strings.ReplaceAll(p.ID, "/", "-")
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("entry %q: id %q does not match %s", p.ID, id, idPattern)
		}
		if strings.HasPrefix(id, "area-") {
			return nil, fmt.Errorf("entry %q: id %q starts with \"area-\" (reserved for rectangle areas)", p.ID, id)
		}
		if prev, ok := seen[id]; ok {
			return nil, fmt.Errorf("entries %q and %q both map to id %q", prev, p.ID, id)
		}
		seen[id] = p.ID
		if p.URLs.PBF == "" {
			return nil, fmt.Errorf("entry %q has no pbf URL", p.ID)
		}
		if ft.Geometry == nil || ft.Geometry.Type != "MultiPolygon" {
			return nil, fmt.Errorf("entry %q has no MultiPolygon geometry", p.ID)
		}
		var g multiPolygon
		if err := json.Unmarshal(ft.Geometry.Coordinates, &g); err != nil {
			return nil, fmt.Errorf("entry %q: geometry: %w", p.ID, err)
		}
		if len(g) == 0 {
			return nil, fmt.Errorf("entry %q has an empty geometry", p.ID)
		}
		out = append(out, &upstream{
			ID: id, UpstreamID: p.ID, Name: plainName(p.Name),
			Parent: strings.ReplaceAll(p.Parent, "/", "-"),
			ISO:    p.ISO, PBFURL: p.URLs.PBF, UpdatesURL: p.URLs.Updates, Geometry: g,
		})
	}
	return out, nil
}

// classify assigns the classes in rule order and fails on an entry no rule
// matches, an unknown parent or a parent cycle.
func classify(entries []*upstream) error {
	byID := make(map[string]*upstream, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
	}
	for _, e := range entries {
		if e.Parent != "" && byID[e.Parent] == nil {
			return fmt.Errorf("entry %q: unknown parent %q", e.UpstreamID, e.Parent)
		}
	}
	for _, e := range entries {
		switch {
		case slices.Contains(collectionIDs, e.ID):
			e.Class = classCollection
		case len(e.ISO) > 0:
			e.Class = classCountry
		case slices.Contains(territoryIDs, e.ID):
			e.Class = classTerritory
		default:
			below, err := belowCountry(e, byID)
			if err != nil {
				return err
			}
			switch {
			case below:
				e.Class = classSubdivision
			case e.Parent == "":
				e.Class = classContinent
			default:
				return fmt.Errorf("entry %q (parent %q) matches no class: extend the collection or territory list", e.UpstreamID, e.Parent)
			}
		}
	}
	return nil
}

// belowCountry reports whether an ancestor of e has ISO country codes.
func belowCountry(e *upstream, byID map[string]*upstream) (bool, error) {
	seen := map[string]bool{e.ID: true}
	for p := byID[e.Parent]; p != nil; p = byID[p.Parent] {
		if seen[p.ID] {
			return false, fmt.Errorf("entry %q: parent cycle at %q", e.UpstreamID, p.ID)
		}
		seen[p.ID] = true
		if len(p.ISO) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// checkGroupings fails when a subdivision covers at least groupingShare of a
// sibling subdivision's polygon and the pair is not a listed enclave.
// Partial overlaps between neighbours are normal: the polygons are buffers.
func checkGroupings(entries []*upstream, simplified map[string]multiPolygon) error {
	siblings := map[string][]*upstream{}
	for _, e := range entries {
		if e.Class == classSubdivision {
			siblings[e.Parent] = append(siblings[e.Parent], e)
		}
	}
	isEnclave := func(inner, outer string) bool {
		return slices.Contains(enclavePairs, [2]string{inner, outer})
	}
	parents := make([]string, 0, len(siblings))
	for p := range siblings {
		parents = append(parents, p)
	}
	sort.Strings(parents)
	var problems []string
	for _, parent := range parents {
		group := siblings[parent]
		boxes := make([]bbox, len(group))
		samples := make([][]point, len(group))
		for i, e := range group {
			b := emptyBBox
			for _, p := range simplified[e.ID] {
				b = b.union(polygonBBox(p))
			}
			boxes[i] = b
			samples[i] = samplePoints(simplified[e.ID])
		}
		for i, outer := range group {
			for j, inner := range group {
				if i == j || !boxes[i].intersects(boxes[j]) {
					continue
				}
				share := coveredShare(samples[j], simplified[outer.ID], boxes[i])
				if share >= groupingShare && !isEnclave(inner.ID, outer.ID) {
					problems = append(problems, fmt.Sprintf("%s covers %.0f%% of its sibling %s", outer.ID, share*100, inner.ID))
				}
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("unlisted groupings (extend the collection list or the enclave list):\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// build assembles the catalogue: the legacy entries first in their former
// order, then the remaining upstream entries in index order, then the
// entries of the previous catalogue (the committed files, nil on a first
// run) that vanished upstream, in their former order (see keepVanished).
func build(entries []*upstream, legacyList []legacy, previous []catalogEntry) ([]catalogEntry, *report, error) {
	rep := &report{Classes: map[string]int{}, DroppedRings: map[string]int{}, RetriedRings: map[string]int{}, NestedShells: map[string]int{}, Antimeridian: map[string][]bbox{}}
	rep.UnusedOverrides = applyISOOverrides(entries)
	if err := classify(entries); err != nil {
		return nil, nil, err
	}
	simplified := make(map[string]multiPolygon, len(entries))
	for _, e := range entries {
		s, st, err := simplify(e.Geometry, simplifyTolerance)
		if err != nil {
			return nil, nil, fmt.Errorf("entry %q: %w", e.UpstreamID, err)
		}
		if len(s) == 0 {
			return nil, nil, fmt.Errorf("entry %q: no polygon left after simplification", e.UpstreamID)
		}
		s, nested, err := repairShells(s)
		if err != nil {
			return nil, nil, fmt.Errorf("entry %q: %w", e.UpstreamID, err)
		}
		if nested > 0 {
			rep.NestedShells[e.ID] = nested
		}
		if st.Dropped > 0 {
			rep.DroppedRings[e.ID] = st.Dropped
		}
		if st.Retried > 0 {
			rep.RetriedRings[e.ID] = st.Retried
		}
		simplified[e.ID] = s
	}
	if err := checkGroupings(entries, simplified); err != nil {
		return nil, nil, err
	}

	byID := make(map[string]*upstream, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
	}
	// offeredID maps a generated id to the id the catalogue offers it under.
	offeredID := map[string]string{}
	notOffered := map[string]bool{}
	legacyIDs := map[string]bool{}
	for _, l := range legacyList {
		if !idPattern.MatchString(l.ID) || strings.HasPrefix(l.ID, "area-") {
			return nil, nil, fmt.Errorf("legacy id %q is invalid", l.ID)
		}
		if legacyIDs[l.ID] {
			return nil, nil, fmt.Errorf("legacy id %q listed twice", l.ID)
		}
		legacyIDs[l.ID] = true
		if l.Missing != nil {
			if byID[l.ID] != nil {
				return nil, nil, fmt.Errorf("legacy id %q is marked missing but exists upstream again", l.ID)
			}
			continue
		}
		target := l.ID
		if l.Target != "" {
			target = l.Target
		}
		if byID[target] == nil {
			return nil, nil, fmt.Errorf("legacy id %q: upstream entry %q not in the index (mark it missing or set a target)", l.ID, target)
		}
		if _, dup := offeredID[target]; dup {
			return nil, nil, fmt.Errorf("upstream entry %q is the target of two legacy ids", target)
		}
		offeredID[target] = l.ID
		if target != l.ID {
			notOffered[target] = true
			// The legacy id shadows an upstream entry of the same id.
			if byID[l.ID] != nil {
				notOffered[l.ID] = true
			}
		}
	}
	for id := range notOffered {
		if legacyID, isTarget := offeredID[id]; isTarget {
			rep.NotOffered = append(rep.NotOffered, id+" (offered as "+legacyID+")")
		} else {
			rep.NotOffered = append(rep.NotOffered, id+" (shadowed by a legacy id)")
		}
	}
	sort.Strings(rep.NotOffered)
	offered := func(id string) string {
		if o, ok := offeredID[id]; ok {
			return o
		}
		return id
	}
	for _, e := range entries {
		// A shadowed entry has no offered id its children could point to.
		if notOffered[e.Parent] && offeredID[e.Parent] == "" {
			return nil, nil, fmt.Errorf("entry %q: its parent %q is not offered", e.UpstreamID, e.Parent)
		}
	}
	continentOf := func(e *upstream) string {
		top := e
		for top.Parent != "" {
			top = byID[top.Parent]
		}
		return offered(top.ID)
	}

	fromUpstream := func(e *upstream, id string) (catalogEntry, error) {
		bb := entryBBox(e.Geometry)
		if len(bb.Dropped) > 0 {
			rep.Antimeridian[id] = bb.Dropped
		}
		if bb.BBox.width() > 180 {
			rep.PolarCaps = append(rep.PolarCaps, id)
		}
		poly, err := json.Marshal(struct {
			Type        string       `json:"type"`
			Coordinates multiPolygon `json:"coordinates"`
		}{"MultiPolygon", simplified[e.ID]})
		if err != nil {
			return catalogEntry{}, err
		}
		parent := ""
		if e.Parent != "" {
			parent = offered(e.Parent)
		}
		return catalogEntry{
			ID: id, UpstreamID: e.UpstreamID, Name: e.Name, Label: e.Name,
			Parent: parent, Continent: continentOf(e), Class: e.Class,
			ISO: slices.Clone(e.ISO), PBFURL: e.PBFURL, UpdatesURL: e.UpdatesURL,
			BBox: bb.BBox, Polygon: poly,
		}, nil
	}

	out := make([]catalogEntry, 0, len(entries)+len(legacyList))
	for _, l := range legacyList {
		if m := l.Missing; m != nil {
			out = append(out, catalogEntry{
				ID: l.ID, Name: m.Name, Label: l.Label, Parent: m.Parent,
				Continent: m.Parent, Class: m.Class, ISO: slices.Clone(m.ISO),
				PBFURL: m.URL, BBox: l.BBox, SizeMB: l.SizeMB, SourceMissing: true,
			})
			rep.SourceMissing = append(rep.SourceMissing, l.ID)
			continue
		}
		target := l.ID
		if l.Target != "" {
			target = l.Target
		}
		c, err := fromUpstream(byID[target], l.ID)
		if err != nil {
			return nil, nil, err
		}
		delete(rep.Antimeridian, l.ID) // the hand-written bbox replaces it
		rep.PolarCaps = slices.DeleteFunc(rep.PolarCaps, func(s string) bool { return s == l.ID })
		c.Label, c.BBox, c.SizeMB = l.Label, l.BBox, l.SizeMB
		if l.Class != "" {
			c.Class = l.Class
		}
		if l.ISO != nil {
			c.ISO = slices.Clone(l.ISO)
		}
		out = append(out, c)
	}
	for _, e := range entries {
		if legacyIDs[e.ID] || notOffered[e.ID] {
			continue
		}
		c, err := fromUpstream(e, e.ID)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, c)
	}
	out, kept, err := keepVanished(out, previous, notOffered)
	if err != nil {
		return nil, nil, err
	}
	rep.SourceMissing = append(rep.SourceMissing, kept...)
	for _, c := range out {
		// A kept entry's bbox was accepted when it was generated.
		if c.BBox.width() > 180 && !slices.Contains(rep.PolarCaps, c.ID) && !slices.Contains(kept, c.ID) {
			return nil, nil, fmt.Errorf("entry %q: bbox wider than 180°", c.ID)
		}
		if c.BBox[0] >= c.BBox[2] || c.BBox[1] >= c.BBox[3] {
			return nil, nil, fmt.Errorf("entry %q: empty bbox %v", c.ID, c.BBox)
		}
		if !c.SourceMissing {
			rep.Classes[c.Class]++
		}
	}
	return out, rep, nil
}

// keepVanished appends every entry of the previous catalogue whose id the
// new one lacks, as a source-missing entry: installed areas and rectangles
// that use the id keep their name, class, ISO codes, parent and bbox and
// report the missing source instead of an unknown region. Like the
// source-missing legacy entries it keeps its last download URL (the loader
// requires one) and has no updates URL, upstream id or polygon. It fails
// when a vanished id is now offered under a legacy id (a renamed entry
// needs a legacy target, not a dead copy) and when a kept entry's parent or
// continent is in neither catalogue.
func keepVanished(out, previous []catalogEntry, notOffered map[string]bool) ([]catalogEntry, []string, error) {
	have := make(map[string]bool, len(out)+len(previous))
	for _, c := range out {
		have[c.ID] = true
	}
	var kept []string
	for _, p := range previous {
		if have[p.ID] {
			continue
		}
		if notOffered[p.ID] {
			return nil, nil, fmt.Errorf("entry %q of the previous catalogue is now offered under a legacy id: keep it as a legacy entry instead", p.ID)
		}
		out = append(out, catalogEntry{
			ID: p.ID, Name: plainName(p.Name), Label: plainName(p.Label), Parent: p.Parent, Continent: p.Continent,
			Class: p.Class, ISO: slices.Clone(p.ISO), PBFURL: p.PBFURL, BBox: p.BBox,
			SizeMB: p.SizeMB, SourceMissing: true,
		})
		have[p.ID] = true
		kept = append(kept, p.ID)
	}
	for _, c := range out[len(out)-len(kept):] {
		if c.Parent != "" && !have[c.Parent] {
			return nil, nil, fmt.Errorf("kept entry %q: parent %q is in neither catalogue", c.ID, c.Parent)
		}
		if !have[c.Continent] {
			return nil, nil, fmt.Errorf("kept entry %q: continent %q is in neither catalogue", c.ID, c.Continent)
		}
		if c.PBFURL == "" {
			return nil, nil, fmt.Errorf("kept entry %q has no download URL", c.ID)
		}
	}
	return out, kept, nil
}
