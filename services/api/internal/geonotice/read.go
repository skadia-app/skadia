package geonotice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/maptile"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

const (
	// tileFormat counts the forms of a tile. Raise it with every change of
	// what a tile contains: browsers keep tiles until their state changes.
	tileFormat = 1
	// MaxTileZoom is the deepest zoom with tiles of their own.
	MaxTileZoom = 14
	// shapeZoom is the first zoom with lines and areas besides the symbols.
	shapeZoom = 8
)

// ErrNotFound: there is no such notice, or not any more.
var ErrNotFound = errors.New("no such notice")

// Reader answers what the map shows of the stored notices. It follows the
// licenses of this version of Skadia: a notice under one that was struck off
// is gone at once, also before the next load. The sources belong to one layer
// of the map, and Tile, Status and Detail are for closures and hints.
type Reader struct {
	DB      *pgxpool.Pool
	Sources []Source
}

// allowed is a query of the source, name and address of every checked
// license, with allowedArgs as its first three parameters.
const allowed = `SELECT * FROM unnest($1::text[], $2::text[], $3::text[]) AS a(source_key, license_name, license_uri)`

func (r Reader) keys() []string {
	keys := make([]string, len(r.Sources))
	for i, s := range r.Sources {
		keys[i] = s.Key
	}
	return keys
}

// stale reports whether the last success of the source is too long ago.
func (s Source) stale(lastSuccess *time.Time, now time.Time) bool {
	return lastSuccess != nil && now.Sub(*lastSuccess) > s.StaleAfter
}

func (r Reader) allowedArgs(more ...any) []any {
	var keys, names, uris []string
	for _, s := range r.Sources {
		for _, l := range s.Licenses {
			keys, names, uris = append(keys, s.Key), append(names, l.Name), append(uris, l.URI)
		}
	}
	return append([]any{keys, names, uris}, more...)
}

func (r Reader) source(key string) Source {
	return r.Sources[slices.IndexFunc(r.Sources, func(s Source) bool { return s.Key == key })]
}

// revisions is an expression for the revisions of all shown sources.
const revisions = `coalesce((SELECT string_agg(key || ' ' || revision, ',' ORDER BY key)
	FROM geo_notice_sources WHERE key = ANY($1::text[])), '')`

// tileState names the content of the tiles: any change of it is a new state.
func tileState(revisions string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d %s %s", tileFormat, termsDigest, revisions))
	return hex.EncodeToString(sum[:12])
}

// tileBound is the extent of a tile with a margin of 64 of 4096 units, as its
// shapes have. Degrees beyond 180 are fine here, a transformed envelope would
// jump to the other side of the world.
func tileBound(z, x, y uint32) orb.Bound {
	return maptile.New(x, y, maptile.Zoom(z)).Bound(1.0 / 64)
}

// Tile returns a vector tile and the state it belongs to. Both come from the
// same snapshot. The tile does not depend on the time: when a notice starts
// and ends is part of it, and the browser decides what to show.
func (r Reader) Tile(ctx context.Context, z, x, y uint32) (data []byte, state string, err error) {
	var stored string
	near := tileBound(z, x, y)
	err = r.DB.QueryRow(ctx, `
		WITH allowed AS (`+allowed+`),
		tile AS (SELECT ST_TileEnvelope($4, $5, $6) AS envelope),
		hit AS (
			SELECT n.id, n.kind, n.activities = ARRAY['climbing'] AS climbing_only,
			       extract(epoch FROM n.valid_from)::bigint AS "from",
			       CASE WHEN n.end_provisional THEN NULL ELSE extract(epoch FROM n.valid_until)::bigint END AS until,
			       n.first_day::text AS first_day, a.geom, a.symbol, t.envelope
			FROM tile t
			JOIN geo_notice_areas a ON a.geom && ST_MakeEnvelope($8, $9, $10, $11, 4326)
			JOIN geo_notices n ON n.id = a.notice_id
			JOIN allowed USING (source_key, license_name, license_uri)
		),
		symbols AS (
			SELECT id, kind, climbing_only, "from", until, first_day,
			       ST_AsMVTGeom(ST_Transform(symbol, 3857), envelope, 4096, 0) AS geom
			FROM hit
		),
		shapes AS (
			SELECT id, kind, climbing_only, "from", until, first_day,
			       ST_AsMVTGeom(ST_Transform(geom, 3857), envelope, 4096, 64) AS geom
			FROM hit WHERE $4 >= $7 AND ST_Dimension(geom) > 0
		)
		SELECT `+revisions+`,
		       coalesce((SELECT ST_AsMVT(s, 'symbols', 4096, 'geom') FROM symbols s WHERE geom IS NOT NULL), '')
		       || coalesce((SELECT ST_AsMVT(s, 'shapes', 4096, 'geom') FROM shapes s WHERE geom IS NOT NULL), '')`,
		r.allowedArgs(z, x, y, shapeZoom, near.Min.Lon(), near.Min.Lat(), near.Max.Lon(), near.Max.Lat())...).Scan(&stored, &data)
	if err != nil {
		return nil, "", fmt.Errorf("read a tile of notices: %w", err)
	}
	return data, tileState(stored), nil
}

// Status is the state of all sources.
type Status struct {
	ServerTime time.Time      `json:"server_time"`
	TileState  string         `json:"tile_state"`
	Sources    []SourceStatus `json:"sources"`
}

// SourceStatus is the state of one source and whom its notices come from.
type SourceStatus struct {
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	URL         string     `json:"url"`
	LastSuccess *time.Time `json:"last_success"` // null: never
	Stale       bool       `json:"stale"`
	// Unlicensed counts the notices that are missing because nobody checked
	// their license.
	Unlicensed int      `json:"unlicensed"`
	Credits    []Credit `json:"credits"`
}

// Credit names who has to be named for a part of the notices.
type Credit struct {
	Author   Party   `json:"author"`
	License  License `json:"license"`
	Required bool    `json:"required"` // by the license
	// Datasets are the author's own offers of the notices; none: only the
	// source offers them.
	Datasets []Dataset `json:"datasets"`
}

// Status returns the state of the sources at the given time.
func (r Reader) Status(ctx context.Context, now time.Time) (Status, error) {
	out := Status{ServerTime: now.UTC(), Sources: []SourceStatus{}}
	for _, s := range r.Sources {
		out.Sources = append(out.Sources, SourceStatus{Key: s.Key, Name: s.Name, URL: s.URL, Credits: []Credit{}})
	}
	rows, err := r.DB.Query(ctx, `
		WITH allowed AS (`+allowed+`)
		SELECT `+revisions+`, s.key, s.last_success_at, s.unlicensed, n.*
		FROM geo_notice_sources s
		LEFT JOIN LATERAL (
			SELECT a.source_key IS NOT NULL AS shown, n.publisher_id, n.publisher_name, coalesce(n.publisher_url, ''),
			       coalesce(n.organization_name, ''), coalesce(n.organization_url, ''),
			       n.license_name, n.license_uri, n.activities, count(*)
			FROM geo_notices n LEFT JOIN allowed a USING (source_key, license_name, license_uri)
			WHERE n.source_key = s.key
			GROUP BY 1, 2, 3, 4, 5, 6, 7, 8, 9
			ORDER BY 1, 2, 3, 4, 5, 6, 7, 8, 9
		) n ON true
		WHERE s.key = ANY($1)`, r.allowedArgs()...)
	if err != nil {
		return Status{}, fmt.Errorf("read the state of the notices: %w", err)
	}
	var (
		stored, key                                     string
		success                                         *time.Time
		unlicensed                                      int
		shown                                           *bool
		pubID, pubName, pubURL, orgName, orgURL, ln, lu *string
		activities                                      []string
		count                                           *int
	)
	_, err = pgx.ForEachRow(rows, []any{&stored, &key, &success, &unlicensed, &shown, &pubID, &pubName, &pubURL, &orgName, &orgURL, &ln, &lu, &activities, &count}, func() error {
		st := &out.Sources[slices.IndexFunc(out.Sources, func(s SourceStatus) bool { return s.Key == key })]
		source := r.source(key)
		st.LastSuccess, st.Stale = success, source.stale(success, now)
		st.Unlicensed = max(st.Unlicensed, unlicensed)
		switch {
		case shown == nil: // no notices
		case !*shown:
			st.Unlicensed += *count
		default:
			c := source.credit(Party{ID: *pubID, Name: *pubName, URL: *pubURL}, Party{Name: *orgName, URL: *orgURL},
				License{Name: *ln, URI: *lu}, activities)
			st.Credits = addCredit(st.Credits, c)
		}
		return nil
	})
	if err != nil {
		return Status{}, fmt.Errorf("read the state of the notices: %w", err)
	}
	out.TileState = tileState(stored)
	return out, nil
}

// credit names the author of a notice: its publisher, or the organization
// behind it when the source publishes it itself.
func (t Terms) credit(publisher, organization Party, license License, activities []string) Credit {
	author := publisher
	if publisher.Name == t.Name && organization.Name != "" {
		author = organization
	}
	i := slices.IndexFunc(t.Licenses, func(l CheckedLicense) bool { return l.License == license })
	return Credit{Author: author, License: license, Required: i >= 0 && t.Licenses[i].Attribution,
		Datasets: t.datasets(publisher.ID, activities)}
}

// addCredit joins credits of the same author and license.
func addCredit(credits []Credit, c Credit) []Credit {
	i := slices.IndexFunc(credits, func(o Credit) bool { return o.Author.Name == c.Author.Name && o.License == c.License })
	if i < 0 {
		c.Datasets = slices.Clone(c.Datasets)
		return append(credits, c)
	}
	for _, d := range c.Datasets {
		if !slices.Contains(credits[i].Datasets, d) {
			credits[i].Datasets = append(credits[i].Datasets, d)
		}
	}
	slices.SortFunc(credits[i].Datasets, func(a, b Dataset) int { return cmp.Compare(a.Title, b.Title) })
	return credits
}

// Detail is everything the map shows about one notice.
type Detail struct {
	ID             int64             `json:"id"`
	Kind           string            `json:"kind"`
	Reason         string            `json:"reason"`
	Activities     []string          `json:"activities"`
	Names          map[string]string `json:"names"`
	Descriptions   map[string]string `json:"descriptions"`
	URL            string            `json:"url,omitempty"`
	From           time.Time         `json:"from"`
	Until          time.Time         `json:"until"` // the first instant after the end
	EndProvisional bool              `json:"end_provisional"`
	FirstDay       string            `json:"first_day"` // at the place of the notice
	LastDay        string            `json:"last_day"`
	DayFrom        string            `json:"day_from,omitempty"` // "HH:MM"
	DayUntil       string            `json:"day_until,omitempty"`
	OneWay         bool              `json:"one_way"`
	Organization   *Party            `json:"organization"`
	Publisher      Party             `json:"publisher"`
	Credit         Credit            `json:"credit"`
	Source         Party             `json:"source"`
	LastSuccess    *time.Time        `json:"last_success"`
	Stale          bool              `json:"stale"`
}

// Detail returns a notice by its number, or ErrNotFound.
func (r Reader) Detail(ctx context.Context, id int64, now time.Time) (Detail, error) {
	found, err := r.details(ctx, r.DB, []int64{id}, now)
	if err != nil {
		return Detail{}, err
	}
	if len(found) == 0 {
		return Detail{}, ErrNotFound
	}
	return found[0], nil
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// details returns the notices with these numbers, without those that are gone.
func (r Reader) details(ctx context.Context, q querier, ids []int64, now time.Time) ([]Detail, error) {
	rows, err := q.Query(ctx, `
		WITH allowed AS (`+allowed+`)
		SELECT n.id, n.source_key, n.kind, n.reason, n.activities, n.names, n.descriptions, coalesce(n.url, ''),
		       n.valid_from, n.valid_until, n.end_provisional, n.first_day::text,
		       n.time_zone,
		       coalesce(left(n.day_from::text, 5), ''), coalesce(left(n.day_until::text, 5), ''), n.one_way,
		       coalesce(n.organization_name, ''), coalesce(n.organization_url, ''),
		       n.publisher_id, n.publisher_name, coalesce(n.publisher_url, ''),
		       n.license_name, n.license_uri, s.last_success_at
		FROM geo_notices n
		JOIN allowed USING (source_key, license_name, license_uri)
		JOIN geo_notice_sources s ON s.key = n.source_key
		WHERE n.id = ANY($4)`, r.allowedArgs(ids)...)
	if err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d Detail, err error) {
		var key, zone string
		var organization Party
		var license License
		if err := row.Scan(
			&d.ID, &key, &d.Kind, &d.Reason, &d.Activities, &d.Names, &d.Descriptions, &d.URL,
			&d.From, &d.Until, &d.EndProvisional, &d.FirstDay, &zone, &d.DayFrom, &d.DayUntil, &d.OneWay,
			&organization.Name, &organization.URL, &d.Publisher.ID, &d.Publisher.Name, &d.Publisher.URL,
			&license.Name, &license.URI, &d.LastSuccess); err != nil {
			return Detail{}, err
		}
		_, location := timezone.Resolve(zone)
		d.LastDay = d.Until.Add(-time.Second).In(location).Format(time.DateOnly)
		source := r.source(key)
		if organization.Name != "" {
			d.Organization = &organization
		}
		d.Source = Party{Name: source.Name, URL: source.URL}
		d.Credit = source.credit(d.Publisher, organization, license, d.Activities)
		d.Stale = source.stale(d.LastSuccess, now)
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}
	return found, nil
}
