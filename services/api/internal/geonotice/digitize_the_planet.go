package geonotice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// platformKey is the source of trail closures.
const platformKey = "digitize_the_planet"

// maxPlatformPages bounds one listing, about 15 times of what the source
// has today.
const maxPlatformPages = 400

// platformFeed reads version 2 of the API of the Digitize the Planet
// platform.
type platformFeed struct {
	client *httpfetch.Client
	base   string // with a slash at the end
	terms  Terms
}

// DigitizeThePlanet is the source of closed trails and climbing rocks. A nil
// client asks the public service.
func DigitizeThePlanet(client *httpfetch.Client, base string) Source {
	terms := termsOf(platformKey)
	if client == nil {
		base = terms.API
		client = httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(base)}})
	}
	return Source{
		Terms:   terms,
		Layer:   LayerClosures,
		Feed:    &platformFeed{client: client, base: base, terms: terms},
		TaskKey: "geo_notices." + platformKey,
		Every:   time.Hour,
		// The source changes mostly at night. A day and two hours also leave
		// room for a schedule that an admin set to once a day.
		StaleAfter:    26 * time.Hour,
		MaxUnreadable: 0.1,
		// More than three hours: the source can be down for maintenance.
		Retry: []time.Duration{5 * time.Minute, 15 * time.Minute, 40 * time.Minute, time.Hour, 75 * time.Minute},
	}
}

// Signal is made of everything that changed or was deleted since the day
// before, in universal time as the source counts.
func (f *platformFeed) Signal(ctx context.Context, day time.Time) (string, error) {
	since := day.AddDate(0, 0, -1).Format(time.DateOnly)
	type change struct {
		UUID      string `json:"uuid"`
		UpdatedAt string `json:"updated_at"`
		DeletedAt string `json:"deleted_at"`
	}
	changed, err := allPages(ctx, f, "closures-and-notices",
		url.Values{"updated_after": {since}, "fields": {"uuid,updated_at"}}, func(c change) string { return c.UUID })
	if err != nil {
		return "", err
	}
	deleted, err := allPages(ctx, f, "closures-and-notices/deleted",
		url.Values{"deleted_after": {since}}, func(c change) string { return c.UUID })
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	for _, list := range [][]change{changed, deleted} {
		slices.SortFunc(list, func(a, b change) int { return cmp.Compare(a.UUID, b.UUID) })
		for _, c := range list {
			fmt.Fprintln(sum, c.UUID, c.UpdatedAt, c.DeletedAt)
		}
		fmt.Fprintln(sum)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func (f *platformFeed) Load(ctx context.Context, day time.Time, signal string) (Loaded, error) {
	var sources []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	left := int64(maxStockBytes)
	if err := getJSON(ctx, f.client, f.base+"closures-and-notices-sources", &left, &sources); err != nil {
		return Loaded{}, err
	}
	publishers := map[int64]Party{}
	for _, s := range sources {
		publishers[s.ID] = Party{Name: plainText(s.Name, maxNameRunes), URL: webURL(s.URL)}
	}
	// The source ends a notice by universal time, the notice itself ends by
	// local time: ask for a day more, or it would go too early in the west.
	records, err := allPages(ctx, f, "closures-and-notices", url.Values{
		"ends_after": {day.AddDate(0, 0, -1).Format(time.DateOnly)}, "fields": {"all"},
	}, func(r platformRecord) string { return r.UUID })
	if err != nil {
		return Loaded{}, err
	}
	if again, err := f.Signal(ctx, day); err != nil {
		return Loaded{}, err
	} else if again != signal {
		return Loaded{}, errors.New("the source changed while it was read")
	}
	entries := make([]Entry, 0, len(records))
	for _, r := range records {
		entries = append(entries, f.entry(r, publishers))
	}
	return Loaded{Entries: entries}, nil
}

// allPages reads a listing to its end. It fails unless every page names the
// same total and exactly as many different records arrive: a change while
// turning the pages can push records over the edge of a page.
func allPages[T any](ctx context.Context, f *platformFeed, path string, query url.Values, id func(T) string) ([]T, error) {
	var all []T
	seen := map[string]bool{}
	left := int64(maxStockBytes)
	for page, total := 1, -1; ; page++ {
		if page > maxPlatformPages {
			return nil, fmt.Errorf("%s has more than %d pages", path, maxPlatformPages)
		}
		query.Set("page", strconv.Itoa(page))
		var answer struct {
			Count   *int    `json:"count"`
			Next    *string `json:"next"`
			Results []T     `json:"results"`
		}
		if err := getJSON(ctx, f.client, f.base+path+"?"+query.Encode(), &left, &answer); err != nil {
			return nil, err
		}
		if answer.Count == nil || total >= 0 && total != *answer.Count {
			return nil, fmt.Errorf("%s changed while it was read", path)
		}
		total = *answer.Count
		for _, record := range answer.Results {
			key, err := uuid.Parse(id(record))
			if err != nil {
				return nil, fmt.Errorf("%s has a record without a usable identifier", path)
			}
			seen[key.String()] = true
			all = append(all, record)
		}
		if answer.Next == nil {
			if len(seen) != total || len(all) != total {
				return nil, fmt.Errorf("%s announced %d records and sent %d", path, total, len(seen))
			}
			return all, nil
		}
	}
}

// platformRecord keeps the raw fields, so that one unreadable value costs
// only its own record.
type platformRecord struct {
	UUID   string
	fields map[string]json.RawMessage
}

func (r *platformRecord) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &r.fields); err != nil {
		return err
	}
	r.UUID, _ = field[string](*r, "uuid")
	return nil
}

// field reads a field; false when it is missing, null or of another type.
func field[T any](r platformRecord, name string) (T, bool) {
	var v *T
	if err := json.Unmarshal(r.fields[name], &v); err != nil || v == nil {
		var zero T
		return zero, false
	}
	return *v, true
}

func (f *platformFeed) entry(r platformRecord, publishers map[int64]Party) Entry {
	e := Entry{ID: r.UUID}
	e.License, _ = field[License](r, "license")
	id, _ := field[int64](r, "source_id")
	e.Publisher = publishers[id]
	e.Publisher.ID = strconv.FormatInt(id, 10)
	if e.Publisher.Name == "" {
		e.Publisher.Name, e.Publisher.URL = f.terms.Name, f.terms.URL
	}
	organization, _ := field[struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}](r, "responsible_organization")
	e.Organization = Party{Name: plainText(organization.Name, maxNameRunes), URL: webURL(organization.URL)}

	n, lifted, err := f.notice(r)
	switch {
	case err != nil:
		e.Problem = err.Error()
	case lifted:
		e.Lifted = true
	default:
		e.Notice = n
	}
	return e
}

func (f *platformFeed) notice(r platformRecord) (_ *Notice, lifted bool, err error) {
	n := &Notice{Reason: ReasonOther, Names: map[string]string{}, Descriptions: map[string]string{}}
	kind, _ := field[string](r, "type")
	switch kind {
	case "CLOSURE":
		n.Kind = KindClosure
	case "NOTICE":
		n.Kind = KindHint
	default:
		return nil, false, fmt.Errorf("unknown type %q", kind)
	}
	if id, ok := field[int64](r, "reason_id"); ok {
		n.Reason = cmp.Or(platformReasons[id], ReasonOther)
	}
	activities, ok := field[[]int64](r, "activity_ids")
	if !ok || len(activities) == 0 {
		activities = []int64{0}
	}
	for _, id := range activities {
		n.Activities = append(n.Activities, cmp.Or(platformActivities[id], ActivityOther))
	}
	slices.Sort(n.Activities)
	n.Activities = slices.Compact(n.Activities)

	if n.Areas, err = parseAreas(r.fields["geometry"]); err != nil {
		return nil, false, err
	}
	if lifted, err = n.setDays(r); err != nil || lifted {
		return nil, lifted, err
	}
	if n.UpdatedAt, ok = field[time.Time](r, "updated_at"); !ok {
		return nil, false, fmt.Errorf("no time of the last change")
	}
	for name := range r.fields {
		if lang, ok := strings.CutPrefix(name, "name_"); ok {
			setText(n.Names, lang, r, name, maxNameRunes)
		} else if lang, ok := strings.CutPrefix(name, "description_"); ok {
			setText(n.Descriptions, lang, r, name, maxDescriptionRunes)
		}
	}
	if n.OneWay, ok = field[bool](r, "one_way"); !ok {
		return nil, false, fmt.Errorf("no direction")
	}
	ways, _ := field[[]struct {
		ID    int64    `json:"way_id"`
		Start *float64 `json:"start"`
		End   *float64 `json:"end"`
	}](r, "osm_ways")
	for _, w := range ways {
		if w.ID <= 0 || w.Start == nil || w.End == nil || !isShare(*w.Start) || !isShare(*w.End) {
			return nil, false, fmt.Errorf("unusable way section")
		}
		n.Ways = append(n.Ways, Way{ID: w.ID, Start: *w.Start, End: *w.End})
	}
	n.URL = strings.TrimSuffix(f.terms.API, "api/v2/") + "closures-and-notices/" + url.PathEscape(r.UUID)
	return n, false, nil
}

var languageCode = regexp.MustCompile(`^[a-z]{2}$`)

func isShare(v float64) bool { return v >= 0 && v <= 1 }

func setText(texts map[string]string, lang string, r platformRecord, name string, limit int) {
	if s, ok := field[string](r, name); ok && languageCode.MatchString(lang) {
		if s = plainText(s, limit); s != "" {
			texts[lang] = s
		}
	}
}

// setDays turns the dates of the source, which are days at the place of the
// notice, into instants. lifted: the end lies before the start. The source
// does not describe this case; Skadia takes it for a notice that was called
// off.
func (n *Notice) setDays(r platformRecord) (lifted bool, err error) {
	start, _ := field[string](r, "start_on")
	end, _ := field[string](r, "end_on")
	n.EndProvisional, _ = field[bool](r, "end_on_preliminary")
	from, err1 := time.Parse(time.DateOnly, start)
	until, err2 := time.Parse(time.DateOnly, end)
	if err1 != nil || err2 != nil {
		return false, fmt.Errorf("unusable dates %q to %q", start, end)
	}
	if until.Before(from) {
		return true, nil
	}
	symbol := n.Areas[0].Symbol
	zone, location := timezone.Resolve(enrichment.DetermineTimezone(symbol.Lat(), symbol.Lon()))
	n.Zone = zone
	if n.From, n.Until, err = timezone.CivilRange(start, end, location); err != nil || !n.Until.After(n.From) {
		return false, fmt.Errorf("unusable dates %q to %q in %s", start, end, zone)
	}
	for name, target := range map[string]*string{"daytime_start": &n.DayFrom, "daytime_end": &n.DayUntil} {
		text, ok := field[string](r, name)
		if !ok {
			continue
		}
		at, err := time.Parse(time.TimeOnly, text)
		if err != nil {
			return false, fmt.Errorf("unusable time of day %q", text)
		}
		*target = at.Format(time.TimeOnly)
	}
	return false, nil
}

// platformReasons names the reasons of the source (GET /reasons).
var platformReasons = map[int64]string{
	1: "breeding_season", 2: "mating_season", 3: "hibernation", 4: "sensitive_period", 5: "wildlife",
	6: "construction", 7: "trail_restoration", 8: "damaged_trail", 9: "destroyed_trail",
	10: "damaged_infrastructure", 11: "destroyed_infrastructure", 12: "changed_environment",
	13: "logging", 14: "storm_damage", 15: "transport", 16: "forest_hazards",
	17: "livestock_dogs", 18: "suckler_cows", 19: "hazard", 20: "event", 21: ReasonOther,
}

// platformActivities maps the activities of the source (GET /activities).
// What is missing here, such as camping or fires, is ActivityOther.
var platformActivities = map[int64]string{
	1: ActivityClimbing, 52: ActivityClimbing,
	3: ActivityRiding, 4: ActivityRiding,
	5:  ActivityCycling,
	9:  ActivityMotorVehicles,
	24: ActivityDogs, 25: ActivityDogs,
	2: ActivityAir, 26: ActivityAir, 27: ActivityAir, 29: ActivityAir, 30: ActivityAir, 31: ActivityAir, 55: ActivityAir,
	32: ActivitySnow, 33: ActivitySnow, 34: ActivitySnow, 35: ActivitySnow, 36: ActivitySnow, 56: ActivitySnow, 59: ActivitySnow,
	39: ActivityWater, 45: ActivityWater, 47: ActivityWater, 48: ActivityWater, 49: ActivityWater, 57: ActivityWater,
	50: ActivityAccess,
}
