package geonotice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// AvalancheStatus is the state of the sources of avalanche reports and of
// each warning service behind them.
type AvalancheStatus struct {
	Status
	Services []ServiceStatus `json:"services"`
}

// ServiceStatus is the state of the reports of one warning service.
type ServiceStatus struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Name   string `json:"name"`
	URL    string `json:"url"` // of its current report
	// Feedback is where the service asks for observations.
	Feedback string `json:"feedback,omitempty"`
	// Until is the end of the last report, null when there never was one.
	Until *time.Time `json:"until"`
	// LastSuccess is the last success of the source, or, while a report that
	// still applies is missing there, when the source last had it.
	LastSuccess *time.Time `json:"last_success"` // null: never
	Stale       bool       `json:"stale"`
	// UnknownRegions counts the regions with a current report that are
	// missing because this version of Skadia lacks their outline.
	UnknownRegions int `json:"unknown_regions"`
}

// confirmed is a query of the time when the source last had the reports of a
// publisher, null when that is the last success of the source. A report that
// is over waits for no confirmation. Parameters: the publisher, the end of
// its reports and the time.
func confirmed(publisher, until, now string) string {
	return `CASE WHEN ` + until + ` > ` + now + ` THEN (s.unconfirmed->>` + publisher + `)::timestamptz END`
}

// AvalancheStatus returns the state of the sources at the given time.
func (r Reader) AvalancheStatus(ctx context.Context, now time.Time) (AvalancheStatus, error) {
	status, err := r.Status(ctx, now)
	if err != nil {
		return AvalancheStatus{}, err
	}
	out := AvalancheStatus{Status: status, Services: []ServiceStatus{}}
	for i, s := range r.Sources {
		for _, p := range s.Publishers {
			out.Services = append(out.Services, ServiceStatus{
				ID: p.ID, Source: s.Key, Name: p.Name, URL: p.Datasets[0].URL, Feedback: p.Feedback,
				LastSuccess: status.Sources[i].LastSuccess, Stale: status.Sources[i].Stale,
			})
		}
	}
	rows, err := r.DB.Query(ctx, `
		WITH allowed AS (`+allowed+`)
		SELECT source_key, publisher_id,
		       max(valid_until) FILTER (WHERE coalesce(report->>'no_level', '') <> ALL($4::text[])),
		       coalesce(sum(jsonb_array_length(coalesce(report->'unknown_regions', '[]'))) FILTER (WHERE valid_until > $5), 0)::int,
		       `+confirmed("publisher_id", "max(valid_until)", "$5")+`
		FROM geo_notices JOIN allowed USING (source_key, license_name, license_uri)
		JOIN geo_notice_sources s ON s.key = source_key
		GROUP BY source_key, publisher_id, s.unconfirmed`, r.allowedArgs([]NoLevel{NoReport, OldRegions}, now)...)
	if err != nil {
		return AvalancheStatus{}, fmt.Errorf("read the state of the warning services: %w", err)
	}
	var source, service string
	var until, last *time.Time
	var unknown int
	if _, err = pgx.ForEachRow(rows, []any{&source, &service, &until, &unknown, &last}, func() error {
		if i := slices.IndexFunc(out.Services, func(s ServiceStatus) bool { return s.Source == source && s.ID == service }); i >= 0 {
			out.Services[i].Until, out.Services[i].UnknownRegions = until, unknown
			if last != nil {
				out.Services[i].LastSuccess, out.Services[i].Stale = last, r.source(source).stale(last, now)
			}
		}
		return nil
	}); err != nil {
		return AvalancheStatus{}, fmt.Errorf("read the state of the warning services: %w", err)
	}
	return out, nil
}

// Both area layers use the same clipping bounds, time fields and
// authorization join. Each layer selects its own attributes and kinds.
const areaTileHits = `extract(epoch FROM n.valid_from)::bigint AS "from",
			       extract(epoch FROM n.valid_until)::bigint AS until,
			       a.geom, a.symbol, t.envelope
			FROM tile t
			JOIN geo_notice_areas a ON a.geom && ST_MakeEnvelope($7, $8, $9, $10, 4326)
			JOIN geo_notices n ON n.id = a.notice_id
			JOIN allowed USING (source_key, license_name, license_uri)`

// AvalancheTile returns a vector tile with the regions and the place of the
// number in each of them, like Tile. The regions are part of it from the
// first zoom on: the overview is what the layer is for.
func (r Reader) AvalancheTile(ctx context.Context, z, x, y uint32) (data []byte, state string, err error) {
	var stored string
	near := tileBound(z, x, y)
	err = r.DB.QueryRow(ctx, `
		WITH allowed AS (`+allowed+`),
		tile AS (SELECT ST_TileEnvelope($4, $5, $6) AS envelope),
		hit AS (
			SELECT a.region, n.level,
			       coalesce(n.report->>'no_level' = ANY($11::text[]), false) AS gap,
				   `+areaTileHits+`
			WHERE a.region IS NOT NULL
		),
		regions AS (
			SELECT region, level, gap, "from", until,
			       ST_AsMVTGeom(ST_Transform(geom, 3857), envelope, 4096, 64) AS geom
			FROM hit
		),
		numbers AS (
			SELECT region, level, gap, "from", until,
			       ST_AsMVTGeom(ST_Transform(symbol, 3857), envelope, 4096, 0) AS geom
			FROM hit
		)
		SELECT `+revisions+`,
		       coalesce((SELECT ST_AsMVT(s, 'regions', 4096, 'geom') FROM regions s WHERE geom IS NOT NULL), '')
		       || coalesce((SELECT ST_AsMVT(s, 'numbers', 4096, 'geom') FROM numbers s WHERE geom IS NOT NULL), '')`,
		r.allowedArgs(z, x, y, near.Min.Lon(), near.Min.Lat(), near.Max.Lon(), near.Max.Lat(), []NoLevel{Unreadable, OldRegions})...).Scan(&stored, &data)
	if err != nil {
		return nil, "", fmt.Errorf("read a tile of avalanche reports: %w", err)
	}
	return data, tileState(stored), nil
}

// RegionReport is everything the map shows about the report for a region.
type RegionReport struct {
	Region string            `json:"region"`
	Names  map[string]string `json:"names"`
	Level  *int              `json:"level"` // null: see NoLevel
	Report
	// Titles and Texts are the words of the service, by language.
	Titles      map[string]string `json:"titles"`
	Texts       map[string]string `json:"texts"`
	URL         string            `json:"url"`
	From        time.Time         `json:"from"`
	Until       time.Time         `json:"until"` // the first instant after the end
	Publisher   Party             `json:"publisher"`
	Credit      Credit            `json:"credit"`
	Source      Party             `json:"source"`
	LastSuccess *time.Time        `json:"last_success"` // as in ServiceStatus
	Stale       bool              `json:"stale"`
}

// RegionReport returns the report for a region, or ErrNotFound. It asks for
// the region and not for a notice: every issue has new ones.
func (r Reader) RegionReport(ctx context.Context, region string, now time.Time) (RegionReport, error) {
	d := RegionReport{Region: region}
	var key string
	var license License
	err := r.DB.QueryRow(ctx, `
		WITH allowed AS (`+allowed+`)
		SELECT n.source_key, a.names, n.level, n.report, n.names, n.descriptions, coalesce(n.url, ''),
		       n.valid_from, n.valid_until, n.publisher_id, n.publisher_name, coalesce(n.publisher_url, ''),
		       n.license_name, n.license_uri, coalesce(`+confirmed("n.publisher_id", "n.valid_until", "$5")+`, s.last_success_at)
		FROM geo_notice_areas a
		JOIN geo_notices n ON n.id = a.notice_id
		JOIN allowed USING (source_key, license_name, license_uri)
		JOIN geo_notice_sources s ON s.key = n.source_key
		WHERE a.region = $4
		ORDER BY n.valid_until DESC LIMIT 1`, r.allowedArgs(region, now)...).Scan(
		&key, &d.Names, &d.Level, &d.Report, &d.Titles, &d.Texts, &d.URL, &d.From, &d.Until,
		&d.Publisher.ID, &d.Publisher.Name, &d.Publisher.URL, &license.Name, &license.URI, &d.LastSuccess)
	if errors.Is(err, pgx.ErrNoRows) {
		return RegionReport{}, ErrNotFound
	}
	if err != nil {
		return RegionReport{}, fmt.Errorf("read the report for a region: %w", err)
	}
	d.UnknownRegions = nil // of other regions
	source := r.source(key)
	d.Source = Party{Name: source.Name, URL: source.URL}
	d.Credit = source.credit(d.Publisher, Party{}, license, nil)
	d.Stale = source.stale(d.LastSuccess, now)
	return d, nil
}
