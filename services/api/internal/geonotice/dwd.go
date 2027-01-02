package geonotice

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

type dwdFeed struct {
	terms  Terms
	client *httpfetch.Client
}

// WeatherWarnings lists the complete national snapshots shown on the map.
func WeatherWarnings() []Source {
	t := termsOf("weather_dwd")
	return []Source{{
		Terms: t, Layer: LayerWeather, TaskKey: "geo_notices." + t.Key,
		Snapshot: dwdFeed{t, httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(t.API)}})},
		Every:    3 * time.Minute, StaleAfter: 8 * time.Minute, Retry: []time.Duration{3 * time.Minute, 6 * time.Minute}, EmptyIsValid: true,
	}}
}

func (f dwdFeed) Fetch(ctx context.Context, tag string) (Snapshot, error) {
	headers := http.Header{"User-Agent": {"Skadia"}, "Accept": {"application/zip"}, "Accept-Encoding": {"identity"}}
	if tag != "" {
		headers.Set("If-None-Match", tag)
	}
	resp, err := f.client.Do(ctx, http.MethodGet, f.terms.API, headers)
	if err != nil {
		return Snapshot{}, err
	}
	defer resp.Body.Close()
	snap := Snapshot{Tag: resp.Header.Get("ETag")}
	snap.RetryAfter, _ = outbound.RetryAfter(resp.Header.Get("Retry-After"), time.Now())
	if modified := resp.Header.Get("Last-Modified"); modified != "" {
		if snap.Produced, err = http.ParseTime(modified); err != nil {
			return snap, err
		}
	}
	switch resp.StatusCode {
	case http.StatusNotModified:
		snap.Unchanged = true
		return snap, nil
	case http.StatusOK:
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
		if err != nil {
			return snap, err
		}
		if len(raw) > maxPageBytes {
			return snap, errors.New("weather archive too large")
		}
		err = f.decode(ctx, raw, &snap)
		return snap, err
	default:
		return snap, &httpfetch.StatusError{StatusCode: resp.StatusCode, URL: f.terms.API}
	}
}

// DWD distributes a full CAP 1.2 stock by event. Updates already describe
// what remains after a partial cancellation. Never replay references.
func (f dwdFeed) decode(ctx context.Context, raw []byte, snap *Snapshot) error {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	if len(z.File) > 4096 {
		return errors.New("too many weather warnings")
	}
	seen := map[string]bool{}
	left := int64(maxStockBytes)
	for _, file := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		alert, err := readAlert(file, &left)
		if err != nil {
			return err
		}
		if strings.TrimSpace(alert.ID) == "" || strings.TrimSpace(alert.ID) != alert.ID || seen[alert.ID] {
			return errors.New("missing or duplicate alert identifier")
		}
		seen[alert.ID] = true
		if alert.Status == "Test" || alert.Status == "Exercise" {
			continue
		}
		e, err := alert.entry(f.terms)
		if err != nil {
			return err
		}
		if e.Notice == nil {
			snap.Unmapped++
			continue
		}
		snap.Entries = append(snap.Entries, e)
	}
	return nil
}

type capAlert struct {
	XMLName xml.Name  `xml:"urn:oasis:names:tc:emergency:cap:1.2 alert"`
	ID      string    `xml:"identifier"`
	Status  string    `xml:"status"`
	Scope   string    `xml:"scope"`
	Type    string    `xml:"msgType"`
	Sent    time.Time `xml:"sent"`
	Info    []capInfo `xml:"info"`
}

type capInfo struct {
	Language    string    `xml:"language"`
	Event       string    `xml:"event"`
	Urgency     string    `xml:"urgency"`
	Severity    string    `xml:"severity"`
	Responses   []string  `xml:"responseType"`
	Codes       []capCode `xml:"eventCode"`
	Effective   time.Time `xml:"effective"`
	Onset       time.Time `xml:"onset"`
	Expires     time.Time `xml:"expires"`
	Headline    string    `xml:"headline"`
	Description string    `xml:"description"`
	Instruction string    `xml:"instruction"`
	Areas       []capArea `xml:"area"`
}

type capCode struct {
	Key   string `xml:"valueName"`
	Value string `xml:"value"`
}
type capArea struct {
	Polygons []string  `xml:"polygon"`
	Codes    []capCode `xml:"geocode"`
	Altitude *float64  `xml:"altitude"`
	Ceiling  *float64  `xml:"ceiling"`
}

// encoding/xml otherwise silently keeps the last value of a repeated
// scalar and accepts child elements belonging to another vocabulary.
type capTokens struct {
	*xml.Decoder
	parents []map[string]bool
}

func (d *capTokens) Token() (xml.Token, error) {
	tok, err := d.Decoder.Token()
	if err != nil {
		return nil, err
	}
	switch elem := tok.(type) {
	case xml.StartElement:
		if elem.Name.Space != "urn:oasis:names:tc:emergency:cap:1.2" || len(d.parents) > 8 {
			return nil, errors.New("unexpected CAP namespace or depth")
		}
		if len(d.parents) > 0 {
			if err := checkCAPField(d.parents[len(d.parents)-1], elem.Name.Local); err != nil {
				return nil, err
			}
		}
		d.parents = append(d.parents, make(map[string]bool))
	case xml.EndElement:
		d.parents = d.parents[:len(d.parents)-1]
	}
	return tok, nil
}

// Keep the duplicate check in sync with the decoder. Only slices collect
// multiple elements. XMLName describes the element itself.
var capScalarFields = func() map[string]bool {
	fields := make(map[string]bool)
	for _, typ := range []reflect.Type{
		reflect.TypeFor[capAlert](), reflect.TypeFor[capInfo](),
		reflect.TypeFor[capArea](), reflect.TypeFor[capCode](),
	} {
		for field := range typ.Fields() {
			if field.Name != "XMLName" && field.Type.Kind() != reflect.Slice {
				fields[field.Tag.Get("xml")] = true
			}
		}
	}
	return fields
}()

func checkCAPField(seen map[string]bool, name string) error {
	if !capScalarFields[name] {
		return nil
	}
	if seen[name] {
		return errors.New("repeated CAP field: " + name)
	}
	seen[name] = true
	return nil
}

func readAlert(file *zip.File, left *int64) (capAlert, error) {
	var a capAlert
	if !strings.HasSuffix(file.Name, ".xml") || file.UncompressedSize64 > uint64(min(*left, maxPageBytes)) {
		return a, errors.New("unexpected or oversized CAP file")
	}
	r, err := file.Open()
	if err != nil {
		return a, err
	}
	defer r.Close()
	body, err := io.ReadAll(io.LimitReader(r, min(*left, maxPageBytes)+1))
	if err != nil {
		return a, err
	}
	if *left -= int64(len(body)); *left < 0 || len(body) > maxPageBytes {
		return a, errors.New("CAP size limit exceeded")
	}
	decoder := xml.NewTokenDecoder(&capTokens{Decoder: xml.NewDecoder(bytes.NewReader(body))})
	if err := decoder.Decode(&a); err != nil {
		return a, err
	}
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			return a, nil
		}
		if data, ok := tok.(xml.CharData); err != nil || !ok || len(bytes.TrimSpace(data)) > 0 {
			return a, errors.New("unexpected data after CAP alert")
		}
	}
}

func (a capAlert) entry(terms Terms) (Entry, error) {
	var e Entry
	if a.Status != "Actual" || a.Scope != "Public" || a.Type != "Alert" && a.Type != "Update" || len(a.Info) != 1 || a.Sent.IsZero() {
		return e, errors.New("unexpected CAP alert")
	}
	i := a.Info[0]
	if i.Language != "de-DE" || strings.TrimSpace(i.Event) == "" || strings.TrimSpace(i.Headline) == "" || strings.TrimSpace(i.Description) == "" || i.Onset.IsZero() || i.Effective.IsZero() || i.Urgency != "Immediate" && i.Urgency != "Future" || slices.Contains(i.Responses, "AllClear") {
		return e, errors.New("incomplete or cancelled CAP warning")
	}
	level := slices.Index([]string{"Minor", "Moderate", "Severe", "Extreme"}, i.Severity) + 1
	if level == 0 {
		return e, errors.New("unknown warning severity")
	}
	if err := i.checkCodes(terms); err != nil {
		return e, err
	}
	areas, err := i.areas()
	if err != nil || len(areas) == 0 || i.Expires.IsZero() {
		return e, err
	}
	e.ID = a.ID
	e.License = terms.Licenses[0].License
	e.Publisher = Party{ID: terms.Key, Name: terms.Name, URL: terms.URL}
	e.Notice = &Notice{
		Kind: KindWeather, Reason: ReasonOther, Activities: []string{}, Names: map[string]string{}, Descriptions: map[string]string{},
		URL: terms.URL, From: i.Onset, Until: i.Expires, Zone: "Europe/Berlin", UpdatedAt: a.Sent, Areas: areas,
		Weather: &Warning{Level: level, Severity: i.Severity, Advance: i.Urgency == "Future", Published: i.Effective, Language: i.Language,
			Event: i.Event, Headline: i.Headline, Description: i.Description, Instruction: i.Instruction},
	}
	return e, nil
}

func (i capInfo) checkCodes(terms Terms) error {
	codes := map[string]string{}
	for _, c := range i.Codes {
		switch c.Key {
		case "LICENSE", "PROFILE_VERSION", "II":
			if _, dup := codes[c.Key]; dup {
				return errors.New("ambiguous CAP event code")
			}
			codes[c.Key] = c.Value
		}
	}
	if !terms.weatherPermitted() || terms.Credit == "" || codes["LICENSE"] != terms.Credit {
		return errLicense
	}
	if codes["PROFILE_VERSION"] != "2.1.14" {
		return errors.New("unreviewed CAP profile")
	}
	if i.Expires.IsZero() {
		if !slices.Contains([]string{"11", "12", "13", "14", "15", "16", "57", "58"}, codes["II"]) {
			return errors.New("missing CAP expiration")
		}
	} else if !i.Expires.After(i.Onset) {
		return errors.New("invalid warning interval")
	}
	return nil
}

func (i capInfo) areas() ([]Area, error) {
	var result []Area
	waterOnly := len(i.Areas) > 0
	for _, a := range i.Areas {
		if len(a.Polygons) == 0 {
			cell := false
			for _, c := range a.Codes {
				switch c.Key {
				case "WARNCELLID":
					cell = true
					waterOnly = waterOnly && len(c.Value) == 9 && strings.ContainsRune("245", rune(c.Value[0])) && strings.Trim(c.Value, "0123456789") == ""
				case "EXCLUDE_POLYGON":
					return nil, errGeometry
				}
			}
			waterOnly = waterOnly && cell
			continue
		}
		parts, err := a.parts()
		if err != nil {
			return nil, err
		}
		result = append(result, parts...)
	}
	if len(result) == 0 && !waterOnly {
		return nil, errGeometry
	}
	return result, nil
}

// CAP-DWD profile, section 3.4: zero and 3000 m denote open bounds.
// Altitudes in CAP are feet. Exclusions belong to this area alone.
func (a capArea) parts() ([]Area, error) {
	if a.Altitude == nil || a.Ceiling == nil || !(*a.Altitude >= 0 && *a.Altitude < *a.Ceiling && *a.Ceiling <= 9842.5197) {
		return nil, errGeometry
	}
	elevation := &Elevation{Above: int(math.Round(*a.Altitude * 0.3048)), Below: int(math.Round(*a.Ceiling * 0.3048))}
	if elevation.Below == 3000 {
		elevation.Below = 0
	}
	parts := make([]Area, 0, len(a.Polygons))
	for _, text := range a.Polygons {
		ring, err := capRing(text)
		if err != nil {
			return nil, err
		}
		parts = append(parts, Area{Geometry: orb.Polygon{ring}, Elevation: elevation})
	}
	for _, c := range a.Codes {
		if c.Key != "EXCLUDE_POLYGON" {
			continue
		}
		if len(parts) != 1 {
			return nil, errGeometry
		}
		hole, err := capRing(c.Value)
		if err != nil {
			return nil, err
		}
		parts[0].Geometry = append(parts[0].Geometry.(orb.Polygon), hole)
	}
	return parts, nil
}

func capRing(text string) (orb.Ring, error) {
	var ring orb.Ring
	for pair := range strings.FieldsSeq(text) {
		lat, lon, ok := strings.Cut(pair, ",")
		x, ex := strconv.ParseFloat(lon, 64)
		y, ey := strconv.ParseFloat(lat, 64)
		if !ok || ex != nil || ey != nil || !(math.Abs(x) <= 180 && math.Abs(y) <= maxLatitude) {
			return nil, errGeometry
		}
		ring = append(ring, orb.Point{x, y})
	}
	if len(ring) < 4 || !ring.Closed() {
		return nil, errGeometry
	}
	return ring, nil
}
