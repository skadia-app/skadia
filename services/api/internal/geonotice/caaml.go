package geonotice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// decisive is the language whose file decides about levels, regions and
// validity. The files of the other languages only add their texts.
const decisive = "de"

// maxReportTime bounds how long a report can apply. A wrong year must not
// keep a danger level on the map.
const maxReportTime = 8 * 24 * time.Hour

// reportFeed reads avalanche reports in the form of CAAML version 6, one
// JSON file for each language.
type reportFeed struct {
	client *httpfetch.Client
	terms  Terms
}

// AvalancheReports returns the sources of avalanche reports.
func AvalancheReports() []Source {
	var sources []Source
	for _, terms := range checked {
		if len(terms.Files) == 0 {
			continue
		}
		var hosts []string
		for _, address := range terms.Files {
			hosts = append(hosts, httpfetch.HostOf(address))
		}
		sources = append(sources, avalancheReports(terms, httpfetch.New(httpfetch.Options{AllowedHosts: hosts})))
	}
	return sources
}

func avalancheReports(terms Terms, client *httpfetch.Client) Source {
	const every = 15 * time.Minute
	return Source{
		Terms:   terms,
		Feed:    &reportFeed{client: client, terms: terms},
		Layer:   LayerAvalanche,
		TaskKey: "geo_notices." + terms.Key,
		Every:   every,
		// Six attempts in a row are missing.
		StaleAfter: 90 * time.Minute,
		Issues:     true,
		// A good two hours, never slower than the schedule.
		Retry: slices.Concat([]time.Duration{5 * time.Minute}, slices.Repeat([]time.Duration{every}, 8)),
	}
}

// languages returns the languages of the source, the decisive one first.
func (f *reportFeed) languages() []string {
	others := slices.DeleteFunc(slices.Sorted(maps.Keys(f.terms.Files)), func(l string) bool { return l == decisive })
	return append([]string{decisive}, others...)
}

// missing is the mark of a file that the source does not have, as in summer.
const missing = "missing"

// Signal is a line with the mark of each file. A new or late translation
// changes it as well.
func (f *reportFeed) Signal(ctx context.Context, _ time.Time) (string, error) {
	var signal strings.Builder
	for _, language := range f.languages() {
		mark, err := f.mark(ctx, f.terms.Files[language])
		if err != nil {
			if language == decisive || ctx.Err() != nil {
				return "", err
			}
			mark = "unknown"
		}
		signal.WriteString(markLine(language, mark))
	}
	return signal.String(), nil
}

func markLine(language, mark string) string { return language + " " + mark + "\n" }

// mark asks for the validator of a file without its content.
func (f *reportFeed) mark(ctx context.Context, address string) (string, error) {
	resp, err := request(ctx, f.client, http.MethodHead, address)
	if httpfetch.IsNotFound(err) {
		return missing, nil
	}
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if mark := resp.Header.Get("ETag"); mark != "" {
		return mark, nil
	}
	left := int64(maxStockBytes)
	_, mark, err := f.file(ctx, address, &left)
	return mark, err
}

// file reads a file and its mark.
func (f *reportFeed) file(ctx context.Context, address string, left *int64) (file reportFile, mark string, err error) {
	resp, err := request(ctx, f.client, http.MethodGet, address)
	if httpfetch.IsNotFound(err) {
		return reportFile{}, missing, nil
	}
	if err != nil {
		return reportFile{}, "", err
	}
	raw, err := readBody(resp, address, left)
	if err != nil {
		return reportFile{}, "", err
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return reportFile{}, "", fmt.Errorf("read %s: %w", address, err)
	}
	if file.Bulletins == nil {
		return reportFile{}, "", fmt.Errorf("read %s: no list of reports", address)
	}
	sum := sha256.Sum256(raw)
	return file, cmp.Or(resp.Header.Get("ETag"), hex.EncodeToString(sum[:])), nil
}

func (f *reportFeed) Load(ctx context.Context, _ time.Time, signal string) (Loaded, error) {
	left := int64(maxStockBytes)
	file, mark, err := f.file(ctx, f.terms.Files[decisive], &left)
	if err != nil {
		return Loaded{}, err
	}
	if !strings.HasPrefix(signal, markLine(decisive, mark)) {
		return Loaded{}, errors.New("the source changed while it was read")
	}
	var out Loaded
	translations := map[string]map[string]bulletin{}
	for _, language := range f.languages()[1:] {
		translation, _, err := f.file(ctx, f.terms.Files[language], &left)
		if err != nil {
			if ctx.Err() != nil {
				return Loaded{}, err
			}
			out.Again = true
			continue
		}
		byID := map[string]bulletin{}
		for _, b := range translation.Bulletins {
			byID[b.BulletinID] = b
		}
		translations[language] = byID
	}
	if out.Entries, err = f.entries(file.Bulletins, translations); err != nil {
		return Loaded{}, err
	}
	return out, nil
}

// The parts of CAAML that Skadia reads. Fields that can miss or be new in
// one report without harm are read leniently later.
type (
	reportFile struct {
		Bulletins []bulletin `json:"bulletins"`
	}
	bulletin struct {
		BulletinID      string `json:"bulletinID"`
		PublicationTime string `json:"publicationTime"`
		ValidTime       struct {
			StartTime string `json:"startTime"`
			EndTime   string `json:"endTime"`
		} `json:"validTime"`
		Regions []struct {
			RegionID string `json:"regionID"`
		} `json:"regions"`
		DangerRatings []struct {
			MainValue string `json:"mainValue"`
			limits
			CustomData struct {
				CH struct {
					Subdivision string `json:"subdivision"`
				} `json:"CH"`
			} `json:"customData"`
		} `json:"dangerRatings"`
		AvalancheProblems []struct {
			ProblemType string   `json:"problemType"`
			Aspects     []string `json:"aspects"`
			Comment     string   `json:"comment"`
			limits
		} `json:"avalancheProblems"`
		Highlights        string `json:"highlights"`
		AvalancheActivity struct {
			Highlights string `json:"highlights"`
			Comment    string `json:"comment"`
		} `json:"avalancheActivity"`
	}
	limits struct {
		Elevation struct {
			LowerBound looseText `json:"lowerBound"`
			UpperBound looseText `json:"upperBound"`
		} `json:"elevation"`
		ValidTimePeriod looseText `json:"validTimePeriod"`
	}
)

// looseText is a text that may come as another value, such as a number.
type looseText string

func (t *looseText) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = string(raw)
	}
	*t = looseText(s)
	return nil
}

// ownReport is a report as far as it concerns one warning service.
type ownReport struct {
	bulletin
	service CheckedPublisher
	regions []string
}

// issue is what a file says for one warning service.
type issue struct {
	from, until time.Time
	named       map[string]bool // regions of the reports
	unknown     bool            // one of them has no outline
}

// add counts a report as part of the issue.
func (i *issue) add(r ownReport, from, until time.Time, unknown bool) error {
	if from.Before(i.from) {
		i.from = from
	}
	if until.After(i.until) {
		i.until = until
	}
	for _, id := range r.regions {
		if i.named[id] {
			return fmt.Errorf("region %s is in two reports", id)
		}
		i.named[id] = true
	}
	i.unknown = i.unknown || unknown
	return nil
}

// ownReports splits the reports by warning service. Regions of services that
// other sources have are left out before anything else.
func (f *reportFeed) ownReports(bulletins []bulletin) ([]ownReport, error) {
	var reports []ownReport
	for _, b := range bulletins {
		if len(b.Regions) == 0 {
			return nil, fmt.Errorf("report %q names no regions", b.BulletinID)
		}
		regions := map[string][]string{}
		for _, r := range b.Regions {
			if service, ok := f.terms.serviceOf(r.RegionID); ok && !slices.Contains(regions[service.ID], r.RegionID) {
				regions[service.ID] = append(regions[service.ID], r.RegionID)
			}
		}
		for _, service := range f.terms.Publishers {
			if own := regions[service.ID]; len(own) > 0 {
				reports = append(reports, ownReport{b, service, own})
			}
		}
	}
	return reports, nil
}

// entries turns the reports into notices, one for each warning service that
// a report concerns.
func (f *reportFeed) entries(bulletins []bulletin, translations map[string]map[string]bulletin) ([]Entry, error) {
	reports, err := f.ownReports(bulletins)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	issues := map[string]*issue{}
	unreadable := 0
	for _, r := range reports {
		from, until, err := r.validity()
		if err != nil {
			return nil, err
		}
		n := f.notice(r, from, until, translations)
		if issues[r.service.ID] == nil {
			issues[r.service.ID] = &issue{from: from, until: until, named: map[string]bool{}}
		}
		if err := issues[r.service.ID].add(r, from, until, len(n.Report.UnknownRegions) > 0); err != nil {
			return nil, err
		}
		if n.Report.NoLevel == Unreadable {
			unreadable++
		}
		entries = append(entries, f.entry(r.service, r.BulletinID, n))
	}
	if 2*unreadable > len(reports) {
		return nil, fmt.Errorf("the danger level of %d of %d reports is unreadable", unreadable, len(reports))
	}
	for _, service := range f.terms.Publishers {
		if i := issues[service.ID]; i != nil {
			if n := f.rest(service, *i); n != nil {
				entries = append(entries, f.entry(service, "rest", n))
			}
		}
	}
	return entries, nil
}

func (f *reportFeed) entry(service CheckedPublisher, id string, n *Notice) Entry {
	return Entry{
		ID:        service.ID + "/" + id,
		License:   License{Name: "CC BY 4.0", URI: "https://creativecommons.org/licenses/by/4.0/"},
		Publisher: Party{ID: service.ID, Name: service.Name, URL: f.terms.URL},
		Notice:    n,
	}
}

// blank is an avalanche notice without what the report says. Reason and
// activities have a fixed value: they describe closures.
func blank(service CheckedPublisher, from, until time.Time) *Notice {
	return &Notice{
		Kind: KindAvalanche, Reason: ReasonOther, Activities: []string{ActivitySnow},
		Names: map[string]string{}, Descriptions: map[string]string{}, URL: service.Datasets[0].URL,
		From: from, Until: until, Zone: "UTC", UpdatedAt: from,
		Report: &Report{Ratings: []Rating{}, Problems: []Problem{}},
	}
}

func (f *reportFeed) notice(r ownReport, from, until time.Time, translations map[string]map[string]bulletin) *Notice {
	n := blank(r.service, from, until)
	if at, err := time.Parse(time.RFC3339, r.PublicationTime); err == nil {
		n.Report.Published, n.UpdatedAt = &at, at
	}
	n.Report.Ratings, n.Report.Problems = r.ratings(), r.problems()
	n.Report.setNoLevel()
	n.setReportTexts(decisive, r.bulletin)
	for language, reports := range translations {
		if t, ok := reports[r.BulletinID]; ok && t.PublicationTime == r.PublicationTime {
			n.setReportTexts(language, t)
		}
	}
	outlines := outlinesOn(r.service.ID, until)
	for _, id := range r.regions {
		if region, ok := outlines[id]; ok {
			n.Areas = append(n.Areas, region.area())
		} else {
			n.Report.UnknownRegions = append(n.Report.UnknownRegions, plainText(id, maxNameRunes))
		}
	}
	return n
}

// outlinesOn returns the regions of a service on the day a report ends: its
// main day, as it is made for the day after the evening on which it starts.
func outlinesOn(service string, until time.Time) map[string]Region {
	regions := map[string]Region{}
	for _, r := range regionsOf(service) {
		if r.appliesOn(until.UTC().Format(time.DateOnly)) {
			regions[r.ID] = r
		}
	}
	return regions
}

// rest is a notice about the regions of a service that none of its reports
// names, nil when there are none. When the issue names regions that Skadia
// does not know, the outlines have changed and there may well be a report.
func (f *reportFeed) rest(service CheckedPublisher, i issue) *Notice {
	n := blank(service, i.from, i.until)
	n.Report.NoLevel = NoReport
	if i.unknown {
		n.Report.NoLevel = OldRegions
	}
	outlines := outlinesOn(service.ID, i.until)
	for _, id := range slices.Sorted(maps.Keys(outlines)) {
		if !i.named[id] {
			n.Areas = append(n.Areas, outlines[id].area())
		}
	}
	if len(n.Areas) == 0 {
		return nil
	}
	return n
}

func (b bulletin) validity() (from, until time.Time, err error) {
	from, err1 := time.Parse(time.RFC3339, b.ValidTime.StartTime)
	until, err2 := time.Parse(time.RFC3339, b.ValidTime.EndTime)
	if err1 != nil || err2 != nil || !until.After(from) || until.Sub(from) > maxReportTime {
		return from, until, fmt.Errorf("report %q has the unusable validity %q to %q", b.BulletinID, b.ValidTime.StartTime, b.ValidTime.EndTime)
	}
	return from, until, nil
}

var (
	dangerLevels = map[string]int{"low": 1, "moderate": 2, "considerable": 3, "high": 4, "very_high": 5}
	noLevels     = map[string]NoLevel{"no_rating": NotRated, "no_snow": NoSnow}
	levelSteps   = map[string]string{"minus": "-", "neutral": "=", "plus": "+"}
	dayTimes     = map[string]string{"": "all_day", "all_day": "all_day", "earlier": "earlier", "later": "later"}
	problemTypes = []string{
		"new_snow", "wind_slab", "persistent_weak_layers", "wet_snow", "gliding_snow", "cornices",
		"no_distinct_avalanche_problem", "favourable_situation",
	}
	compass = []string{"N", "NE", "E", "SE", "S", "SW", "W", "NW"}
)

func (b bulletin) ratings() []Rating {
	ratings := []Rating{}
	for _, d := range b.DangerRatings {
		r := Rating{Level: dangerLevels[d.MainValue], NoLevel: noLevels[d.MainValue], Band: d.band()}
		if r.Level == 0 && r.NoLevel == "" {
			r.NoLevel = Unreadable
		}
		if r.Level > 0 {
			r.Step = levelSteps[d.CustomData.CH.Subdivision]
		}
		ratings = append(ratings, r)
	}
	return ratings
}

func (b bulletin) problems() []Problem {
	problems := []Problem{}
	for _, d := range b.AvalancheProblems {
		p := Problem{Type: d.ProblemType, Aspects: []string{}, Band: d.band()}
		if !slices.Contains(problemTypes, p.Type) {
			p.Type = "other"
		}
		for _, aspect := range compass {
			if slices.Contains(d.Aspects, aspect) {
				p.Aspects = append(p.Aspects, aspect)
			}
		}
		problems = append(problems, p)
	}
	return problems
}

func (l limits) band() Band {
	b := Band{Above: string(l.Elevation.LowerBound), Below: string(l.Elevation.UpperBound), Time: dayTimes[string(l.ValidTimePeriod)]}
	if b.Above == "0" {
		b.Above = ""
	}
	b.Unclear = b.Time == ""
	for _, bound := range []*string{&b.Above, &b.Below} {
		if *bound != "" && !isAltitude(*bound) {
			*bound, b.Unclear = "", true
		}
	}
	return b
}

func isAltitude(s string) bool {
	m, err := strconv.Atoi(s)
	return s == "treeline" || err == nil && m > 0 && m < 9000
}

// setReportTexts stores the texts of a report: its key message as the title
// and the assessment of the danger, or what it says about each problem.
func (n *Notice) setReportTexts(language string, b bulletin) {
	if title := reportText(b.AvalancheActivity.Highlights, maxNameRunes); title != "" {
		n.Names[language] = title
	}
	parts := []string{b.Highlights, b.AvalancheActivity.Comment}
	if b.AvalancheActivity.Comment == "" {
		for _, p := range b.AvalancheProblems {
			parts = append(parts, p.Comment)
		}
	}
	var texts []string
	for _, part := range parts {
		// Problems of the same kind of avalanche share their text.
		if text := reportText(part, maxDescriptionRunes); text != "" && !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	if len(texts) > 0 {
		n.Descriptions[language] = plainText(strings.Join(texts, "\n\n"), maxDescriptionRunes)
	}
}

var (
	lineTags  = regexp.MustCompile(`(?i)\s*<(?:br\s*/?|/p|/h[1-6]|/li|/ul)\s*>\s*`)
	otherTags = regexp.MustCompile(`</?[a-zA-Z][^<>]*>`)
)

// reportText turns a text with line breaks as HTML into plain text.
func reportText(s string, limit int) string {
	return plainText(otherTags.ReplaceAllString(lineTags.ReplaceAllString(s, "\n"), ""), limit)
}
