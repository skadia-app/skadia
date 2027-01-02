package geonotice

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/paulmach/orb/geojson"
)

// The outlines and names of the regions that avalanche reports are made for,
// one file for each warning service. cmd/gen-avalanche-regions generates them
// from the collection of the European services (CC0 1.0). The weekly check of
// the services compares them with the collection.
//
//go:embed regions/*.json
var regionFiles embed.FS

// Region is a region of an avalanche warning service. The outline applies
// from the day Start to the day before End; "" is no limit.
type Region struct {
	ID       string            `json:"id"`
	Start    string            `json:"start,omitempty"`
	End      string            `json:"end,omitempty"`
	Names    map[string]string `json:"names"` // by language
	Geometry *geojson.Geometry `json:"geometry"`
}

func (r Region) appliesOn(day string) bool { return r.Start <= day && (r.End == "" || day < r.End) }

func (r Region) area() Area {
	symbol, _ := symbolPoint(r.Geometry.Coordinates)
	return Area{Geometry: r.Geometry.Coordinates, Symbol: symbol, Region: r.ID, Names: r.Names}
}

// regionsOf returns the regions of a warning service.
var regionsOf = func() func(service string) []Region {
	read := sync.OnceValue(func() map[string][]Region {
		all := map[string][]Region{}
		for _, service := range AvalancheServices() {
			raw, err := regionFiles.ReadFile("regions/" + service + ".json")
			if err != nil {
				panic(fmt.Sprintf("geonotice: %v", err))
			}
			var file struct{ Regions []Region }
			if err := json.Unmarshal(raw, &file); err != nil {
				panic(fmt.Sprintf("geonotice: regions of %s: %v", service, err))
			}
			all[service] = file.Regions
		}
		return all
	})
	return func(service string) []Region { return read()[service] }
}()

// AvalancheServices returns the identifiers of the warning services in
// sources.json. The identifiers of their regions start with them.
func AvalancheServices() []string {
	var ids []string
	for _, terms := range checked {
		if len(terms.Files) == 0 {
			continue
		}
		for _, p := range terms.Publishers {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// serviceOf returns the warning service that a region belongs to.
func (t Terms) serviceOf(region string) (CheckedPublisher, bool) {
	for _, p := range t.Publishers {
		if strings.HasPrefix(region, p.ID+"-") {
			return p, true
		}
	}
	return CheckedPublisher{}, false
}
