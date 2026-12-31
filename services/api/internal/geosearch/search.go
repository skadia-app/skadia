package geosearch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

type Source string

const (
	SourceLocal    Source = "local"
	SourceExternal Source = "external"
)

type ExternalPolicy string

const (
	ExternalPolicyDisabled      ExternalPolicy = "disabled"
	ExternalPolicyManualConfirm ExternalPolicy = "manual_confirm"
	ExternalPolicyAllowed       ExternalPolicy = "allowed"
)

type ExternalStatus string

const (
	ExternalStatusDisabled                 ExternalStatus = "disabled"
	ExternalStatusUnconfigured             ExternalStatus = "unconfigured"
	ExternalStatusAvailable                ExternalStatus = "available"
	ExternalStatusCached                   ExternalStatus = "cached"
	ExternalStatusUnreachable              ExternalStatus = "unreachable"
	ExternalStatusRateLimited              ExternalStatus = "rate_limited"
	ExternalStatusRequiresUserConfirmation ExternalStatus = "requires_user_confirmation"
	ExternalStatusSkippedByPrivacyPolicy   ExternalStatus = "skipped_by_privacy_policy"
	ExternalStatusSkipped                  ExternalStatus = "skipped"
)

type LocalStatus string

const (
	LocalStatusAvailable   LocalStatus = "available"
	LocalStatusUnavailable LocalStatus = "unavailable"
)

type QuotaStatus string

const (
	QuotaStatusAvailable   QuotaStatus = "available"
	QuotaStatusRateLimited QuotaStatus = "rate_limited"
	QuotaStatusUnlimited   QuotaStatus = "unlimited"
)

type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type SearchOptions struct {
	Query            string
	Type             string
	Limit            int
	Near             *Point
	UserID           string
	IncludeExternal  bool
	PrivateInput     bool
	ConsentToken     string
	ConsentConfirmed bool
	// Lang is the language for online results (de, en, fr, it or es); ""
	// leaves the choice to the online service.
	Lang string
}

type Result struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Subtype    string   `json:"subtype,omitempty"`
	Lat        float64  `json:"lat"`
	Lng        float64  `json:"lng"`
	Similarity float64  `json:"similarity,omitempty"`
	DistanceM  *float64 `json:"distance_m,omitempty"`
	Source     Source   `json:"source"`
	Area       *Area    `json:"area,omitempty"`

	// Object describes the geometry behind the result and identifies local map
	// objects for callers that create references; it is not part of the response.
	Object MapObject `json:"-"`

	// match is how the name matches the query; it ranks local results
	// (rankLocalResults) and is not part of the response, like population
	// (of a place, 0 when unknown) and osmID (of a place, or the lowest of
	// the segments of a street), which also rank them.
	match              matchKind
	population         int64
	osmID              int64
	referenceDistanceM *float64 // distance to the original reference while ranking by locality
}

// Geometry kinds of a map object. Only a point is a place of its own; the
// coordinates of a line or an area are one point on it.
const (
	GeometryPoint   = "point"
	GeometryLine    = "line"
	GeometryPolygon = "polygon"
)

// MapObject identifies the map object behind a result. Nodes, ways and
// relations are numbered independently, so OsmID alone does not identify one.
// Empty fields are unknown.
type MapObject struct {
	Kind     string // "node", "way" or "relation"
	OsmID    int64  // as stored: the import negates the relation ids of places
	Geometry string // GeometryPoint, GeometryLine or GeometryPolygon
}

type SearchResult struct {
	Results        []Result        `json:"results"`
	Count          int             `json:"count"`
	LocalStatus    LocalStatus     `json:"local_status"`
	ExternalStatus ExternalStatus  `json:"external_status"`
	Quota          *QuotaState     `json:"rate_limit,omitempty"`
	ConsentRequest *ConsentRequest `json:"consent_request,omitempty"`
	// Online reports whether online search is on for the user and whether
	// this local search suggests it (local requests only).
	Online *OnlineState `json:"online,omitempty"`
	// AddressDetected reports a house number or postcode in the query; the
	// local map data has neither.
	AddressDetected bool `json:"address_detected"`
	// ReferenceCountryCode is the country of the reference point, so a list
	// can leave out the country of results in the same country.
	ReferenceCountryCode string `json:"reference_country_code,omitempty"`
}

// OnlineState says whether online search is available to the user (Enabled)
// and whether the local results call for it (Suggested): the query holds an
// address part, its locality was not found, or no name matched well.
type OnlineState struct {
	Enabled   bool `json:"enabled"`
	Suggested bool `json:"suggested"`
}

type QuotaState struct {
	Status         QuotaStatus `json:"status"`
	LimitPerHour   int         `json:"limit_per_hour,omitempty"`
	Remaining      int         `json:"remaining,omitempty"`
	ResetAt        time.Time   `json:"reset_at"`
	BlockingReason string      `json:"blocking_reason,omitempty"`
	Used           bool        `json:"-"`
}

type ConsentRequest struct {
	Reason string `json:"reason"`
}

type LocalSearcher interface {
	SearchLocal(context.Context, SearchOptions) (LocalResult, error)
}

// LocalResult is the outcome of a local search.
type LocalResult struct {
	Results []Result
	// AddressDetected: the query holds a house number or postcode.
	AddressDetected bool
	// LocalityUnresolved: the query names a locality ("Street, Town") that
	// was not found or is ambiguous, so the results are not limited to it.
	LocalityUnresolved bool
	// ReferenceCountryCode is the country of the reference point.
	ReferenceCountryCode string
	// HasStrongMatch: a result matches exactly, by prefix or as a whole
	// word.
	HasStrongMatch bool
}

type ForwardSearcher interface {
	ForwardSearch(context.Context, SearchOptions) ([]Result, error)
}

// QuotaLimiter checks and consumes external geocoding quota.
type QuotaLimiter interface {
	Check(ctx context.Context, userID string) QuotaState
	Allow(ctx context.Context, userID string) QuotaState
}

type ServiceConfig struct {
	Local        LocalSearcher
	External     ForwardSearcher
	Policy       ExternalPolicy
	Cache        *Cache
	Quota        *Limiter
	QuotaLimiter QuotaLimiter
	// OnlineEnabled: online search is available on the instance and on for
	// the user; reported to the client with the local results.
	OnlineEnabled bool
}

type Service struct {
	local         LocalSearcher
	external      ForwardSearcher
	policy        ExternalPolicy
	cache         *Cache
	quota         QuotaLimiter
	onlineEnabled bool
}

func NewService(cfg ServiceConfig) *Service {
	policy := cfg.Policy
	if policy == "" {
		policy = ExternalPolicyDisabled
	}
	quota := cfg.QuotaLimiter
	if quota == nil {
		quota = NewLimiterQuotaAdapter(cfg.Quota)
	}
	return &Service{
		local:         cfg.Local,
		external:      cfg.External,
		policy:        policy,
		cache:         cfg.Cache,
		quota:         quota,
		onlineEnabled: cfg.OnlineEnabled,
	}
}

func (s *Service) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	opts = normalizeOptions(opts)
	out := SearchResult{
		LocalStatus:    LocalStatusAvailable,
		ExternalStatus: ExternalStatusSkipped,
	}

	if opts.Type != "external" {
		var local LocalResult
		if s.local == nil {
			out.LocalStatus = LocalStatusUnavailable
		} else if res, err := s.local.SearchLocal(ctx, opts); err != nil {
			out.LocalStatus = LocalStatusUnavailable
		} else {
			local = res
			out.Results = append(out.Results, res.Results...)
			out.AddressDetected = res.AddressDetected
			out.ReferenceCountryCode = res.ReferenceCountryCode
		}
		out.Online = &OnlineState{
			Enabled: s.onlineEnabled,
			Suggested: s.onlineEnabled &&
				(local.AddressDetected || local.LocalityUnresolved || !local.HasStrongMatch),
		}
	}

	if opts.IncludeExternal && (opts.Type == "all" || opts.Type == "external" || opts.Type == "place") {
		external, status, quota, consent := s.searchExternal(ctx, opts)
		out.ExternalStatus = status
		out.Quota = quota
		out.ConsentRequest = consent
		out.Results = append(out.Results, external...)
	}

	if out.Results == nil {
		out.Results = []Result{}
	}
	out.Count = len(out.Results)
	return out, nil
}

func (s *Service) searchExternal(ctx context.Context, opts SearchOptions) ([]Result, ExternalStatus, *QuotaState, *ConsentRequest) {
	switch s.policy {
	case ExternalPolicyDisabled:
		if opts.PrivateInput {
			return nil, ExternalStatusSkippedByPrivacyPolicy, nil, nil
		}
		return nil, ExternalStatusDisabled, nil, nil
	case ExternalPolicyManualConfirm:
		if s.external == nil {
			return nil, ExternalStatusUnconfigured, new(s.quota.Check(ctx, opts.UserID)), nil
		}
		if !opts.ConsentConfirmed {
			return nil, ExternalStatusRequiresUserConfirmation, new(s.quota.Check(ctx, opts.UserID)), &ConsentRequest{Reason: "external_lookup"}
		}
	case ExternalPolicyAllowed:
	default:
		return nil, ExternalStatusDisabled, nil, nil
	}

	if s.external == nil {
		return nil, ExternalStatusUnconfigured, new(s.quota.Check(ctx, opts.UserID)), nil
	}

	key := externalCacheKey(opts)
	if cached, ok := s.cache.get(key); ok {
		quota := s.quota.Check(ctx, opts.UserID)
		return cached, ExternalStatusCached, new(quota), nil
	}

	quota := s.quota.Allow(ctx, opts.UserID)
	if quota.Status == QuotaStatusRateLimited {
		return nil, ExternalStatusRateLimited, &quota, nil
	}

	results, err := s.external.ForwardSearch(ctx, opts)
	if err != nil {
		return nil, ExternalStatusUnreachable, &quota, nil
	}
	for i := range results {
		if results[i].Source == "" {
			results[i].Source = SourceExternal
		}
	}
	s.cache.set(key, results)
	return results, ExternalStatusAvailable, &quota, nil
}

func normalizeOptions(opts SearchOptions) SearchOptions {
	// NFC, the form map data names use, so a decomposed "o" plus combining
	// diaeresis matches a stored precomposed letter.
	opts.Query = norm.NFC.String(strings.TrimSpace(opts.Query))
	if opts.Type == "" {
		opts.Type = "all"
	}
	switch opts.Type {
	case "all", "street", "place", "external":
	default:
		opts.Type = "all"
	}
	if opts.Limit <= 0 {
		opts.Limit = 20
	}
	if opts.Limit > 100 {
		opts.Limit = 100
	}
	return opts
}

// externalCacheKey identifies an online search. The reference point is
// rounded as the online searcher sends it (RoundOnlinePoint), so nearby
// reference points share an entry.
func externalCacheKey(opts SearchOptions) string {
	scope := "global"
	if opts.UserID != "" {
		scope = "user:" + opts.UserID
	}
	near := ""
	if opts.Near != nil {
		p := RoundOnlinePoint(*opts.Near)
		near = fmt.Sprintf("%.1f,%.1f", p.Lat, p.Lng)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		scope,
		strings.ToLower(strings.TrimSpace(opts.Query)),
		opts.Type,
		near,
		fmt.Sprintf("%d", opts.Limit),
		opts.Lang,
	}, "|")))
	return hex.EncodeToString(sum[:])
}

// RoundOnlinePoint rounds a reference point to one decimal (about 11 km)
// before it is sent to an online service: it only weighs results there, and
// the exact map position stays on the server.
func RoundOnlinePoint(p Point) Point {
	return Point{Lat: math.Round(p.Lat*10) / 10, Lng: math.Round(p.Lng*10) / 10}
}
