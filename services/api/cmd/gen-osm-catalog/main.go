// Command gen-osm-catalog generates the region catalogue embedded in
// internal/osm (the JSON files in internal/osm/catalog) from the upstream
// extract index with geometry.
//
// Regenerate from services/api:
//
//	go run ./cmd/gen-osm-catalog \
//	    -index https://download.geofabrik.de/index-v1.json \
//	    -out internal/osm/catalog
//
// -index also accepts a local copy of the index file. The generator derives
// ids (upstream id with "/" replaced by "-"), classifies every entry
// (collection, country, territory, subdivision, continent; see classify.go),
// simplifies the polygons with Douglas-Peucker at 0.01° and rounds them to
// three decimals. A ring that is not simple after that is simplified again at
// a smaller tolerance. The entries of the former hand-written region list
// keep their id, German label and bbox (legacy.go); renamed upstream
// entries are offered under the legacy id only. An entry of the catalogue
// already in -out that vanished upstream stays as source-missing with its
// old values (no polygon, no updates URL), so installed areas keep their id.
// The size hints come from the list in sizes.go, not from the index or the
// network; every entry needs one there.
//
// It fails on an entry no class rule matches, an entry without a size hint,
// a size hint that is not positive or whose id the catalogue lacks, an id
// that does not match
// ^[a-z0-9-]+$ or starts with "area-", an id collision, a subdivision that
// covers 95 % or more of a sibling subdivision unless the pair is a listed
// enclave, a ring that stays non-simple, rings of an entry that touch or
// cross each other, and an output file larger than maxFileBytes. A polygon
// that lies inside another polygon of the same entry is dropped (it adds
// nothing to the union), so every catalogue polygon is a valid
// multipolygon. A report of the class counts, file sizes, dropped and
// re-simplified rings, the dropped nested polygons and the polygon parts
// left out of antimeridian bboxes goes to stderr.
//
// Output: meta.json (generation date, license, file list, catalogue order)
// and per top-level entry <id>.json (everything but subdivisions) and
// <id>-subdivisions.json, one region per line, so a regeneration shows as a
// reviewable diff. Equal input and date give identical bytes. The output is
// a derived database of OpenStreetMap data under ODbL 1.0; see
// internal/osm/catalog/CATALOG_LICENSE.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxIndexBytes bounds the index download and file read.
const maxIndexBytes = 64 << 20

// maxFileBytes is the size limit of one output file; the repository refuses
// files over 500 KB.
const maxFileBytes = 450_000

// maxTotalBytes is the size limit of the whole catalogue.
const maxTotalBytes = 2 << 20

// metaFile is the name of the file listing the others.
const metaFile = "meta.json"

// catalogLicense is written into meta.json.
const catalogLicense = "ODbL-1.0; © OpenStreetMap contributors; extract boundaries © Geofabrik GmbH"

// catalogMeta is the content of meta.json.
type catalogMeta struct {
	Generated string   `json:"generated"`
	License   string   `json:"license"`
	Files     []string `json:"files"`
	Order     []string `json:"order"` // region ids in catalogue order
}

func main() {
	index := flag.String("index", "", "upstream index with geometry: URL or file path (required)")
	out := flag.String("out", "internal/osm/catalog", "output directory")
	date := flag.String("date", time.Now().UTC().Format(time.DateOnly), "generation date written to meta.json")
	flag.Parse()
	if *index == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*index, *out, *date); err != nil {
		fmt.Fprintln(os.Stderr, "gen-osm-catalog:", err)
		os.Exit(1)
	}
}

func run(index, out, date string) error {
	data, err := readIndex(index)
	if err != nil {
		return err
	}
	previous, err := readPrevious(out)
	if err != nil {
		return err
	}
	cat, rep, files, err := generate(data, legacyRegions, sizeHints, previous, date)
	if err != nil {
		return err
	}
	if err := writeDir(out, files); err != nil {
		return err
	}
	printReport(os.Stderr, rep, len(cat), files)
	return nil
}

// generate turns the index document into the catalogue and its files (name
// -> content): every step of a run between reading its inputs and writing
// its output.
func generate(index []byte, legacyList []legacy, sizes map[string]int, previous []catalogEntry, date string) ([]catalogEntry, *report, map[string][]byte, error) {
	entries, err := parseIndex(index)
	if err != nil {
		return nil, nil, nil, err
	}
	cat, rep, err := build(entries, legacyList, previous)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := applySizes(cat, sizes); err != nil {
		return nil, nil, nil, err
	}
	files, err := encode(cat, date)
	if err != nil {
		return nil, nil, nil, err
	}
	return cat, rep, files, nil
}

// readPrevious reads the catalogue currently in dir (the committed files) in
// its order, so entries that vanished upstream can be kept. A directory
// without meta.json has no previous catalogue.
func readPrevious(dir string) ([]catalogEntry, error) {
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var meta catalogMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("previous %s: %w", metaFile, err)
	}
	byID := map[string]catalogEntry{}
	for _, name := range meta.Files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("previous catalogue: %w", err)
		}
		var list []catalogEntry
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, fmt.Errorf("previous %s: %w", name, err)
		}
		for _, c := range list {
			byID[c.ID] = c
		}
	}
	prev := make([]catalogEntry, 0, len(meta.Order))
	for _, id := range meta.Order {
		c, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("previous catalogue: ordered id %q not in its files", id)
		}
		prev = append(prev, c)
	}
	return prev, nil
}

// readIndex reads the index from a URL or a file.
func readIndex(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "http://") {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readLimited(f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "gen-osm-catalog")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
	}
	return readLimited(resp.Body)
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxIndexBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIndexBytes {
		return nil, fmt.Errorf("index larger than %d bytes", maxIndexBytes)
	}
	return data, nil
}

// fileOf is the output file of an entry.
func fileOf(c catalogEntry) string {
	if c.Class == classSubdivision {
		return c.Continent + "-subdivisions.json"
	}
	return c.Continent + ".json"
}

// encode splits the catalogue into its files (name -> content) and checks
// the size limits.
func encode(cat []catalogEntry, date string) (map[string][]byte, error) {
	groups := map[string][]catalogEntry{}
	meta := catalogMeta{Generated: date, License: catalogLicense}
	for _, c := range cat {
		name := fileOf(c)
		if name == metaFile {
			return nil, fmt.Errorf("entry %q would overwrite %s", c.ID, metaFile)
		}
		groups[name] = append(groups[name], c)
		meta.Order = append(meta.Order, c.ID)
	}
	for name := range groups {
		meta.Files = append(meta.Files, name)
	}
	sort.Strings(meta.Files)

	files := make(map[string][]byte, len(groups)+1)
	for name, entries := range groups {
		var buf bytes.Buffer
		buf.WriteString("[\n")
		for i, c := range entries {
			line, err := marshal(c)
			if err != nil {
				return nil, err
			}
			buf.Write(line)
			if i < len(entries)-1 {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString("]\n")
		files[name] = buf.Bytes()
	}
	m, err := json.MarshalIndent(meta, "", " ")
	if err != nil {
		return nil, err
	}
	files[metaFile] = append(m, '\n')

	total := 0
	for name, b := range files {
		if len(b) > maxFileBytes {
			return nil, fmt.Errorf("%s is %d bytes, limit %d: split the catalogue further", name, len(b), maxFileBytes)
		}
		total += len(b)
	}
	if total > maxTotalBytes {
		return nil, fmt.Errorf("catalogue is %d bytes, limit %d", total, maxTotalBytes)
	}
	return files, nil
}

// marshal encodes v without HTML escaping.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// writeDir writes the files into dir and removes other .json files there.
func writeDir(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	for _, p := range old {
		if _, keep := files[filepath.Base(p)]; !keep {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	for name, b := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
			return err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return err
		}
	}
	return nil
}

func printReport(w io.Writer, rep *report, n int, files map[string][]byte) {
	names := make([]string, 0, len(files))
	total := 0
	for name, b := range files {
		names = append(names, name)
		total += len(b)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "catalogue: %d entries, %d files, %d bytes\n", n, len(files), total)
	for _, name := range names {
		fmt.Fprintf(w, "  %-36s %7d\n", name, len(files[name]))
	}
	classes := make([]string, 0, len(rep.Classes))
	for c := range rep.Classes {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	for _, c := range classes {
		fmt.Fprintf(w, "class %-12s %d\n", c, rep.Classes[c])
	}
	fmt.Fprintf(w, "source missing (kept, no polygon): %s\n", strings.Join(rep.SourceMissing, ", "))
	fmt.Fprintf(w, "upstream entries not offered: %s\n", strings.Join(rep.NotOffered, ", "))
	if len(rep.UnusedOverrides) > 0 {
		fmt.Fprintf(w, "ISO overrides without an index entry (remove them): %s\n", strings.Join(rep.UnusedOverrides, ", "))
	}
	printCounts := func(label string, m map[string]int) {
		ids := make([]string, 0, len(m))
		for id := range m {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintf(w, "%s: %s: %d ring(s)\n", label, id, m[id])
		}
	}
	ids := make([]string, 0, len(rep.Antimeridian))
	for id := range rep.Antimeridian {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(w, "antimeridian: %s: parts left out of the bbox: %v\n", id, rep.Antimeridian[id])
	}
	if len(rep.PolarCaps) > 0 {
		fmt.Fprintf(w, "polar caps (bbox spans all longitudes): %s\n", strings.Join(rep.PolarCaps, ", "))
	}
	printCounts("dropped by simplification", rep.DroppedRings)
	printCounts("simplified at a smaller tolerance", rep.RetriedRings)
	printCounts("dropped as nested inside another polygon", rep.NestedShells)
}
