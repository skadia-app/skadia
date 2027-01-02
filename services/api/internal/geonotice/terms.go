package geonotice

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
)

// sourcesJSON holds the terms of use that were checked for each source. The
// weekly check of the services (noticeSources.live.ts and
// avalancheReports.live.ts in frontend/live) reads the same file and compares
// it with what the sources say today.
//
//go:embed sources.json
var sourcesJSON []byte

// Terms is what was checked about a source.
type Terms struct {
	Blocked    bool               `json:"blocked"`
	Type       string             `json:"type"`
	Credit     string             `json:"credit"`
	Key        string             `json:"key"`
	Name       string             `json:"name"`
	URL        string             `json:"url"`
	API        string             `json:"api"`
	Checked    string             `json:"checked"`
	Licenses   []CheckedLicense   `json:"licenses"`
	Publishers []CheckedPublisher `json:"publishers"`
	// Own: the source publishes its notices itself, so its name is the
	// author that a license can ask for.
	Own bool `json:"own"`
	// Files are the addresses of the avalanche reports by language.
	Files map[string]string `json:"files"`
}

// CheckedLicense is a license that allows Skadia to show a notice.
type CheckedLicense struct {
	License
	// Attribution: whoever shows the notice has to name its author.
	Attribution bool `json:"attribution"`
}

// CheckedPublisher is a publisher whose licenses were compared with what it
// says itself.
type CheckedPublisher struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Datasets []Dataset `json:"datasets"`
	// Feedback is where the publisher asks readers for observations.
	Feedback string `json:"feedback"`
}

// Dataset is where a publisher offers its notices itself.
type Dataset struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	// Activity limits the dataset to notices about this activity.
	Activity string `json:"activity,omitempty"`
}

// checked is the content of sources.json. Its digest is part of the signal
// of a load and of the state of the tiles: a changed file counts as new.
var checked, termsDigest = mustReadTerms(sourcesJSON)

func mustReadTerms(raw []byte) ([]Terms, string) {
	var file struct{ Sources []Terms }
	if err := json.Unmarshal(raw, &file); err != nil {
		panic(fmt.Sprintf("geonotice: sources.json: %v", err))
	}
	sum := sha256.Sum256(raw)
	return file.Sources, hex.EncodeToString(sum[:8])
}

func termsOf(key string) Terms {
	i := slices.IndexFunc(checked, func(t Terms) bool { return t.Key == key })
	if i < 0 {
		panic("geonotice: no terms for source " + key)
	}
	return checked[i]
}

func (t Terms) weatherPermitted() bool {
	return !t.Blocked && len(t.Licenses) == 1
}

func (t Terms) avalanche() bool { return t.Type == "avalanche" }

// allows reports whether an entry may be shown: its license is one of the
// checked ones, by name and address, and somebody is named who has to be.
func (t Terms) allows(e Entry) bool {
	i := slices.IndexFunc(t.Licenses, func(l CheckedLicense) bool { return l.License == e.License })
	if i < 0 {
		return false
	}
	return !t.Licenses[i].Attribution || e.Organization.Name != "" || e.Publisher.Name != "" && (t.Own || e.Publisher.Name != t.Name)
}

// datasets returns where the publisher offers notices about the activities
// itself: the datasets for one of them, otherwise those for everything.
func (t Terms) datasets(publisher string, activities []string) []Dataset {
	i := slices.IndexFunc(t.Publishers, func(p CheckedPublisher) bool { return p.ID == publisher })
	if i < 0 {
		return []Dataset{}
	}
	special, general := []Dataset{}, []Dataset{}
	for _, d := range t.Publishers[i].Datasets {
		switch {
		case d.Activity == "":
			general = append(general, d)
		case slices.Contains(activities, d.Activity):
			special = append(special, d)
		}
	}
	if len(special) > 0 {
		return special
	}
	return general
}
