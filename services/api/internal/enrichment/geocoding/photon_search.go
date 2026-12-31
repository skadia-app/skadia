package geocoding

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// DefaultPhotonSearchURL is the forward search endpoint of the public
// Photon instance.
const DefaultPhotonSearchURL = "https://photon.komoot.io/api"

// photonSearchTimeout bounds one online search request.
const photonSearchTimeout = 4 * time.Second

// photonSearchMaxLimit is the most results one search asks for.
const photonSearchMaxLimit = 20

// photonSearchLimiter is the process-wide rate limiter of the interactive
// place search, separate from photonLimiter so background reverse geocoding
// never delays a search; on the public server both share one limit, see
// waitPhoton. Each user is limited further by the search quota.
var photonSearchLimiter = rate.NewLimiter(rate.Limit(2), 2)

// PhotonSearch is a forward search (geosearch.ForwardSearcher) on a
// Photon-compatible endpoint.
type PhotonSearch struct {
	// BaseURL is the search endpoint, set by the instance operator; empty
	// for DefaultPhotonSearchURL.
	BaseURL string
	Client  *http.Client
}

var _ geosearch.ForwardSearcher = (*PhotonSearch)(nil)

type photonSearchResponse struct {
	Features []struct {
		Geometry struct {
			Coordinates []float64 `json:"coordinates"`
		} `json:"geometry"`
		Properties struct {
			Name        string `json:"name"`
			Street      string `json:"street"`
			Housenumber string `json:"housenumber"`
			Postcode    string `json:"postcode"`
			Locality    string `json:"locality"`
			District    string `json:"district"`
			City        string `json:"city"`
			County      string `json:"county"`
			State       string `json:"state"`
			Country     string `json:"country"`
			CountryCode string `json:"countrycode"`
			OSMType     string `json:"osm_type"`
			OSMKey      string `json:"osm_key"`
			OSMValue    string `json:"osm_value"`
			Type        string `json:"type"`
		} `json:"properties"`
	} `json:"features"`
}

// ForwardSearch implements geosearch.ForwardSearcher. The query is sent as
// typed; the reference point only rounded to one decimal.
func (p *PhotonSearch) ForwardSearch(ctx context.Context, opts geosearch.SearchOptions) ([]geosearch.Result, error) {
	base := p.BaseURL
	if base == "" {
		base = DefaultPhotonSearchURL
	}
	// The endpoint comes from the instance configuration, not from a user.
	if err := ValidateOperatorURL(base); err != nil {
		return nil, fmt.Errorf("photon search base url: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, photonSearchTimeout)
	defer cancel()
	if err := waitPhoton(ctx, base, photonSearchLimiter); err != nil {
		return nil, fmt.Errorf("photon search rate-limit wait: %w", err)
	}

	params := url.Values{}
	params.Set("q", opts.Query)
	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}
	params.Set("limit", fmt.Sprint(min(limit, photonSearchMaxLimit)))
	if opts.Near != nil {
		pt := geosearch.RoundOnlinePoint(*opts.Near)
		params.Set("lat", fmt.Sprintf("%.1f", pt.Lat))
		params.Set("lon", fmt.Sprintf("%.1f", pt.Lng))
	}
	endpoint, err := completeEndpoint(base, "api", false)
	if err != nil {
		return nil, fmt.Errorf("photon search build url: %w", err)
	}
	fullURL, err := buildProviderURL(endpoint, params)
	if err != nil {
		return nil, fmt.Errorf("photon search build url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("photon search build request: %w", err)
	}
	req.Header.Set("User-Agent", CurrentUserAgent())
	// The interface language, then English; see Photon.Reverse for why not
	// the lang parameter.
	if opts.Lang != "" {
		accept := opts.Lang
		if accept != "en" {
			accept += ",en"
		}
		req.Header.Set("Accept-Language", accept)
	}
	req.Header.Set("Accept", "application/json")

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: photonSearchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("photon search request: %w", outbound.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("photon search status %d", resp.StatusCode)
	}
	var parsed photonSearchResponse
	if err := decodeResponse(resp.Body, &parsed); err != nil {
		return nil, fmt.Errorf("photon search %w", err)
	}
	results := make([]geosearch.Result, 0, len(parsed.Features))
	for _, f := range parsed.Features {
		if len(f.Geometry.Coordinates) < 2 {
			continue
		}
		if r, ok := photonSearchResult(f.Properties.Name, f.Properties.Street, f.Properties.Housenumber,
			f.Properties.Type, f.Properties.OSMValue, f.Geometry.Coordinates[1], f.Geometry.Coordinates[0]); ok {
			props := f.Properties
			r.Object.Geometry = photonSearchGeometry(props.Type, props.OSMType)
			if r.Type == "address" {
				r.Object.Geometry = geosearch.GeometryPoint
			}
			r.Area = photonArea(props.Locality, props.District, props.City, props.County, props.State,
				props.Country, props.CountryCode, props.Postcode)
			if r.Type == "address" && props.Name != "" && props.Street != "" {
				// A named building or point of interest: its street address.
				r.Area.Street, r.Area.Housenumber = props.Street, props.Housenumber
			}
			results = append(results, r)
		}
	}
	return results, nil
}

// photonSearchResult maps one feature to a result: a house number makes an
// address (named after the building, or as street and number), a street
// stays a street, everything else is a place with its OSM value as subtype.
func photonSearchResult(name, street, housenumber, featureType, osmValue string, lat, lng float64) (geosearch.Result, bool) {
	r := geosearch.Result{Lat: lat, Lng: lng, Source: geosearch.SourceExternal}
	switch {
	case featureType == "house" && housenumber != "":
		r.Type = "address"
		r.Name = name
		if r.Name == "" {
			r.Name = strings.TrimSpace(street + " " + housenumber)
		}
	case featureType == "street":
		r.Type, r.Name = "street", name
	default:
		r.Type, r.Name, r.Subtype = "place", name, osmValue
	}
	if r.Name == "" {
		r.Name = street
	}
	return r, r.Name != ""
}

// Search coordinates represent the result even when it is a whole region.
// A node identifies a point only when the feature itself is not a region.
func photonSearchGeometry(featureType, osmType string) string {
	switch featureType {
	case "country", "state", "county", "city", "district", "locality":
		return geosearch.GeometryPolygon
	case "street":
		return geosearch.GeometryLine
	case "house", "other":
		if osmType == "N" {
			return geosearch.GeometryPoint
		}
	}
	return ""
}

func photonArea(locality, district, city, county, state, country, countryCode, postcode string) *geosearch.Area {
	return &geosearch.Area{
		Locality:     firstNonEmpty(locality, district),
		Municipality: city,
		District:     county,
		State:        state,
		Country:      country,
		CountryCode:  strings.ToUpper(countryCode),
		Postcode:     postcode,
	}
}
