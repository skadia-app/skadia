package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// ---------------------------------------------------------------------------
// Sources
// ---------------------------------------------------------------------------

const sourceCols = `s.id, s.pbf_url, s.replication_url, s.state, s.size_bytes, s.size_checked_at, s.sequence,
	s.source_timestamp, s.fetched_at, s.patched_at, s.download_validator, s.error, s.updated_at`

func scanSource(row pgx.Row) (Source, error) {
	var (
		s      Source
		errRaw []byte
	)
	err := row.Scan(&s.ID, &s.PBFURL, &s.ReplicationURL, &s.State, &s.SizeBytes, &s.SizeCheckedAt, &s.Sequence,
		&s.SourceTimestamp, &s.FetchedAt, &s.PatchedAt, &s.DownloadValidator, &errRaw, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Source{}, ErrNotFound
	}
	if err != nil {
		return Source{}, err
	}
	if len(errRaw) > 0 && string(errRaw) != "null" {
		s.Error = &ErrorInfo{}
		if err := json.Unmarshal(errRaw, s.Error); err != nil {
			return Source{}, fmt.Errorf("source %s error: %w", s.ID, err)
		}
	}
	return s, nil
}

// GetSource returns one source; ErrNotFound when it does not exist.
func GetSource(ctx context.Context, q Querier, id string) (Source, error) {
	return scanSource(q.QueryRow(ctx, `SELECT `+sourceCols+` FROM geo_sources s WHERE s.id = $1`, id))
}

// ListSources returns the sources with the given ids (all sources for nil),
// ordered by id.
func ListSources(ctx context.Context, q Querier, ids []string) ([]Source, error) {
	rows, err := q.Query(ctx, `SELECT `+sourceCols+` FROM geo_sources s
		WHERE $1::text[] IS NULL OR s.id = ANY($1) ORDER BY s.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// EnsureSource creates a source row in state 'known' unless one exists.
func EnsureSource(ctx context.Context, q Querier, id, pbfURL string) error {
	if !ValidID(id) {
		return fmt.Errorf("%w: source %q", ErrInvalidArea, id)
	}
	if _, err := q.Exec(ctx, `INSERT INTO geo_sources (id, pbf_url, state) VALUES ($1, $2, 'known')
		ON CONFLICT (id) DO NOTHING`, id, pbfURL); err != nil {
		return fmt.Errorf("ensure source %s: %w", id, err)
	}
	return nil
}

// RefreshSourceURLs brings the download and replication URLs of the stored
// sources in line with the catalogue: for every geo_sources row whose id is
// a catalogue entry, pbf_url becomes the catalogue URL and replication_url
// the catalogue's updates URL when they differ (an entry without updates URL
// keeps the stored one). Renamed or moved upstream entries thereby stay
// downloadable and patchable. When the replication URL names another feed
// (sameFeed), the stored sequence is cleared: it counts in the old feed, so
// the next patch treats the file as too old (a new download, or
// source_too_old, as redownload_if_too_old says). A mere change of the path
// scheme keeps it. It returns the number of rows changed. The reconcile run
// calls it at its start; adoption writes the same values.
func RefreshSourceURLs(ctx context.Context, q Querier) (int, error) {
	srcs, err := ListSources(ctx, q, nil)
	if err != nil {
		return 0, err
	}
	var (
		ids, urls, repls []string
		resets           []bool
	)
	for _, s := range srcs {
		r, ok := osm.RegionByID(s.ID)
		if !ok || r.URL == "" {
			continue
		}
		stored := ""
		if s.ReplicationURL != nil {
			stored = *s.ReplicationURL
		}
		repl := stored
		if r.UpdatesURL != "" {
			repl = r.UpdatesURL
		}
		if s.PBFURL == r.URL && stored == repl {
			continue
		}
		ids, urls, repls = append(ids, s.ID), append(urls, r.URL), append(repls, repl)
		resets = append(resets, s.Sequence != nil && !sameFeed(stored, repl))
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_sources s SET pbf_url = u.url, replication_url = NULLIF(u.repl, ''),
		       sequence = CASE WHEN u.reset THEN NULL ELSE s.sequence END, updated_at = now()
		  FROM unnest($1::text[], $2::text[], $3::text[], $4::bool[]) AS u(id, url, repl, reset)
		 WHERE s.id = u.id`, ids, urls, repls, resets)
	if err != nil {
		return 0, fmt.Errorf("refresh source URLs: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// sameFeed reports whether two replication URLs name the same feed: equal
// after dropping the scheme and a trailing slash, with the catalogue host's
// older path scheme "<path>-updates" read as "<path>/updates" (the old path
// of an entry that still exists redirects to the new one; file headers carry
// the old form). An empty URL names no feed and matches none.
func sameFeed(a, b string) bool {
	norm := func(u string) string {
		u = strings.TrimSuffix(u, "/")
		if i := strings.Index(u, "://"); i >= 0 {
			u = u[i+3:]
		}
		if base, ok := strings.CutSuffix(u, "-updates"); ok {
			u = base + "/updates"
		}
		return u
	}
	if a == "" || b == "" {
		return false
	}
	return norm(a) == norm(b)
}

// UpsertSource writes every column of a source row (UpdatedAt is set by the
// database).
func UpsertSource(ctx context.Context, q Querier, s Source) error {
	if !ValidID(s.ID) {
		return fmt.Errorf("%w: source %q", ErrInvalidArea, s.ID)
	}
	var errRaw []byte
	if s.Error != nil {
		var err error
		if errRaw, err = json.Marshal(s.Error); err != nil {
			return err
		}
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_sources (id, pbf_url, replication_url, state, size_bytes, size_checked_at, sequence,
		                         source_timestamp, fetched_at, patched_at, download_validator, error, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())
		ON CONFLICT (id) DO UPDATE SET
		    pbf_url = EXCLUDED.pbf_url, replication_url = EXCLUDED.replication_url, state = EXCLUDED.state,
		    size_bytes = EXCLUDED.size_bytes, size_checked_at = EXCLUDED.size_checked_at,
		    sequence = EXCLUDED.sequence, source_timestamp = EXCLUDED.source_timestamp,
		    fetched_at = EXCLUDED.fetched_at, patched_at = EXCLUDED.patched_at,
		    download_validator = EXCLUDED.download_validator, error = EXCLUDED.error, updated_at = now()`,
		s.ID, s.PBFURL, s.ReplicationURL, s.State, s.SizeBytes, s.SizeCheckedAt, s.Sequence,
		s.SourceTimestamp, s.FetchedAt, s.PatchedAt, s.DownloadValidator, errRaw); err != nil {
		return fmt.Errorf("upsert source %s: %w", s.ID, err)
	}
	return nil
}
