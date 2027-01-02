// Command gen-avalanche-regions generates the outlines and names of the
// regions of avalanche reports embedded in internal/geonotice (the files in
// internal/geonotice/regions) from the collection of the European avalanche
// warning services, which is in the public domain (CC0 1.0).
//
// Regenerate from services/api, with the current release of the collection:
//
//	go run ./cmd/gen-avalanche-regions -version v9.7.1
//
// It writes one file for each warning service in sources.json, with one
// region per line. A region whose period is over is left out, one whose
// period starts later is included. It fails on a region without a name in one
// of the languages, without an area, or whose identifier belongs to another
// service.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/geonotice"
)

const (
	collection = "https://gitlab.com/eaws/eaws-regions/-/raw/%s/public/%s"
	maxBytes   = 32 << 20
)

var languages = []string{"de", "en", "es", "fr", "it"}

func main() {
	version := flag.String("version", "", "release of the collection, such as v9.7.1")
	out := flag.String("out", "internal/geonotice/regions", "directory of the generated files")
	flag.Parse()
	if *version == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := generate(context.Background(), *version, *out, time.Now().UTC().Format(time.DateOnly)); err != nil {
		fmt.Fprintln(os.Stderr, "gen-avalanche-regions:", err)
		os.Exit(1)
	}
}

func generate(ctx context.Context, version, out, today string) error {
	names := map[string]map[string]string{}
	for _, language := range languages {
		var list map[string]string
		if err := load(ctx, version, "micro-regions_names/"+language+".json", &list); err != nil {
			return err
		}
		names[language] = list
	}
	for _, service := range geonotice.AvalancheServices() {
		var all geojson.FeatureCollection
		if err := load(ctx, version, "micro-regions/"+service+"_micro-regions.geojson.json", &all); err != nil {
			return err
		}
		regions, err := regionsOf(service, all.Features, names, today)
		if err != nil {
			return fmt.Errorf("%s: %w", service, err)
		}
		if err := write(filepath.Join(out, service+".json"), version, regions); err != nil {
			return err
		}
		fmt.Printf("%s: %d regions\n", service, len(regions))
	}
	return nil
}

func load(ctx context.Context, version, path string, v any) error {
	address := fmt.Sprintf(collection, version, path)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Skadia")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", address, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBytes)).Decode(v); err != nil {
		return fmt.Errorf("%s: %w", address, err)
	}
	return nil
}

func regionsOf(service string, features []*geojson.Feature, names map[string]map[string]string, today string) ([]geonotice.Region, error) {
	var regions []geonotice.Region
	for _, f := range features {
		// The dates are missing, null or a day.
		id, _ := f.Properties["id"].(string)
		start, _ := f.Properties["start_date"].(string)
		end, _ := f.Properties["end_date"].(string)
		if end != "" && end <= today {
			continue
		}
		if !strings.HasPrefix(id, service+"-") {
			return nil, fmt.Errorf("region %q belongs to another service", id)
		}
		area, ok := f.Geometry.(orb.MultiPolygon)
		if !ok || len(area) == 0 {
			return nil, fmt.Errorf("region %s has no area", id)
		}
		r := geonotice.Region{ID: id, Start: start, End: end, Names: map[string]string{}, Geometry: geojson.NewGeometry(area)}
		for language, list := range names {
			if r.Names[language] = strings.Join(strings.Fields(list[id]), " "); r.Names[language] == "" {
				return nil, fmt.Errorf("region %s has no name in %q", id, language)
			}
		}
		regions = append(regions, r)
	}
	if len(regions) == 0 {
		return nil, fmt.Errorf("no regions")
	}
	slices.SortFunc(regions, func(a, b geonotice.Region) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Start, b.Start))
	})
	return regions, nil
}

func write(path, version string, regions []geonotice.Region) error {
	var file bytes.Buffer
	fmt.Fprintf(&file, "{\"version\":%q,\"regions\":[\n", version)
	for i, r := range regions {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		file.Write(line)
		if i < len(regions)-1 {
			file.WriteByte(',')
		}
		file.WriteByte('\n')
	}
	file.WriteString("]}\n")
	return os.WriteFile(path, file.Bytes(), 0o644)
}
