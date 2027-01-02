package geonotice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb/encoding/wkb"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// storedState is what a run finds.
type storedState struct {
	signal  string
	loads   int64
	notices int
	left    leftOut
	issues  map[string]storedIssue // by publisher, of a source with issues
}

// begin reads the state of the source. full forgets the signal of the last
// load, and not only for this run: a retry does not know who asked for the
// first attempt.
func (s Source) begin(ctx context.Context, db *pgxpool.Pool, full bool) (storedState, error) {
	if _, err := db.Exec(ctx, `
		INSERT INTO geo_notice_sources (key) VALUES ($1)
		ON CONFLICT (key) DO UPDATE SET signal = NULL WHERE $2`, s.Key, full); err != nil {
		return storedState{}, fmt.Errorf("prepare the source: %w", err)
	}
	var st storedState
	err := db.QueryRow(ctx, `
		SELECT coalesce(signal, ''), loads, skipped, unlicensed, left_out,
		       (SELECT count(*) FROM geo_notices WHERE source_key = key)
		FROM geo_notice_sources WHERE key = $1`, s.Key).
		Scan(&st.signal, &st.loads, &st.left.skipped, &st.left.unlicensed, &st.left.detail, &st.notices)
	if err != nil {
		return storedState{}, fmt.Errorf("read the source: %w", err)
	}
	if s.Issues {
		if st.issues, err = s.storedIssues(ctx, db); err != nil {
			return storedState{}, fmt.Errorf("read the stored issues: %w", err)
		}
	}
	return st, nil
}

// confirm records that the stock of the signal is still current.
func (s Source) confirm(ctx context.Context, db *pgxpool.Pool, signal string, now time.Time) error {
	if _, err := db.Exec(ctx, `
		UPDATE geo_notice_sources SET last_success_at = greatest(last_success_at, $3)
		WHERE key = $1 AND signal = $2`, s.Key, signal, now); err != nil {
		return fmt.Errorf("confirm the stock: %w", err)
	}
	return nil
}

// save replaces the stock of the source in one transaction. The row of the
// source is locked first; there is no other writer of the notices. A stock
// that was read before a newer one was stored is dropped: the stored one is
// at least as current, so this is a success too.
func (s Source) save(ctx context.Context, db *pgxpool.Pool, st stock, loads int64, signal string, now time.Time) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var current int64
		if err := tx.QueryRow(ctx, `SELECT loads FROM geo_notice_sources WHERE key = $1 FOR UPDATE`, s.Key).Scan(&current); err != nil {
			return fmt.Errorf("lock the source: %w", err)
		}
		if current != loads {
			slog.Info("geo notices: another run stored a newer stock", "source", s.Key)
			return nil
		}
		return s.replace(ctx, tx, st, signal, now)
	})
}

// replace is shared by daily feeds and conditional snapshots. The caller
// already holds the source row lock and has checked ownership.
func (s Source) replace(ctx context.Context, tx pgx.Tx, st stock, signal string, now time.Time) error {
	digests, err := s.storedDigests(ctx, tx)
	if err != nil {
		return fmt.Errorf("read the stored notices: %w", err)
	}
	gone, err := tx.Exec(ctx, `DELETE FROM geo_notices WHERE source_key = $1 AND external_id <> ALL($2)`,
		s.Key, append([]string{}, st.keep...))
	if err != nil {
		return fmt.Errorf("delete notices: %w", err)
	}
	batch, err := s.changes(st.store, digests)
	if err != nil {
		return err
	}
	changed := gone.RowsAffected() > 0 || batch.Len() > 0
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("store notices: %w", err)
	}
	if _, err := tx.Exec(ctx, `
			UPDATE geo_notice_sources
			SET revision = CASE WHEN $2 THEN gen_random_uuid() ELSE revision END,
			    loads = loads + 1, signal = $3, last_success_at = greatest(last_success_at, $4),
			    skipped = $5, unlicensed = $6, left_out = $7,
			    -- The last success before is when the source last had them.
			    unconfirmed = (SELECT coalesce(jsonb_object_agg(p, coalesce(unconfirmed->p, to_jsonb(last_success_at))), '{}')
			                   FROM unnest($8::text[]) AS p)
			WHERE key = $1`,
		s.Key, changed, signal, now, st.left.skipped, st.left.unlicensed, st.left.detail, st.unconfirmed); err != nil {
		return fmt.Errorf("record the stock: %w", err)
	}
	return nil
}

// storedDigests returns the digests of the stored notices by the number the
// source gives them.
func (s Source) storedDigests(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT external_id, digest FROM geo_notices WHERE source_key = $1`, s.Key)
	if err != nil {
		return nil, err
	}
	digests := map[string]string{}
	var id, digest string
	_, err = pgx.ForEachRow(rows, []any{&id, &digest}, func() error {
		digests[id] = digest
		return nil
	})
	return digests, err
}

// digestOf changes with everything that decides what is stored of an entry.
func digestOf(e Entry) (string, error) {
	// The JSON of an entry leaves out the number of its publisher.
	raw, err := json.Marshal([]any{reading, e.Publisher.ID, e})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// changes collects what to write for the entries that are new or differ from
// the stored ones.
func (s Source) changes(entries []Entry, stored map[string]string) (*pgx.Batch, error) {
	batch := &pgx.Batch{}
	for _, e := range entries {
		digest, err := digestOf(e)
		if err != nil {
			return nil, fmt.Errorf("notice %s: %w", e.ID, err)
		}
		if digest == stored[e.ID] {
			continue
		}
		if err := queueNotice(batch, s.Key, digest, e); err != nil {
			return nil, fmt.Errorf("notice %s: %w", e.ID, err)
		}
	}
	return batch, nil
}

// queueNotice adds a new or changed notice. A changed one keeps its number.
func queueNotice(batch *pgx.Batch, source, digest string, e Entry) error {
	n := e.Notice
	_, zone := timezone.Resolve(n.Zone)
	batch.Queue(`
		INSERT INTO geo_notices (source_key, external_id, digest, kind, reason, activities, names, descriptions,
			publisher_id, publisher_name, publisher_url, organization_name, organization_url,
			license_name, license_uri, url, valid_from, valid_until, end_provisional, time_zone, first_day,
			day_from, day_until, one_way, source_updated_at, level, report, weather)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11, ''), nullif($12, ''), nullif($13, ''),
			$14, $15, nullif($16, ''), $17, $18, $19, $20, $21::text::date,
			nullif($22, '')::time, nullif($23, '')::time, $24, $25, nullif($26::int, 0), $27, $28)
		ON CONFLICT (source_key, external_id) DO UPDATE SET
			digest = excluded.digest, kind = excluded.kind, reason = excluded.reason, activities = excluded.activities,
			names = excluded.names, descriptions = excluded.descriptions,
			publisher_id = excluded.publisher_id, publisher_name = excluded.publisher_name, publisher_url = excluded.publisher_url,
			organization_name = excluded.organization_name, organization_url = excluded.organization_url,
			license_name = excluded.license_name, license_uri = excluded.license_uri, url = excluded.url,
			valid_from = excluded.valid_from, valid_until = excluded.valid_until, end_provisional = excluded.end_provisional,
			time_zone = excluded.time_zone, first_day = excluded.first_day,
			day_from = excluded.day_from, day_until = excluded.day_until,
			one_way = excluded.one_way, source_updated_at = excluded.source_updated_at,
			level = excluded.level, report = excluded.report, weather = excluded.weather`,
		source, e.ID, digest, n.Kind, n.Reason, n.Activities, n.Names, n.Descriptions,
		e.Publisher.ID, e.Publisher.Name, e.Publisher.URL, e.Organization.Name, e.Organization.URL,
		e.License.Name, e.License.URI, n.URL, n.From, n.Until, n.EndProvisional, n.Zone, n.From.In(zone).Format(time.DateOnly),
		n.DayFrom, n.DayUntil, n.OneWay, n.UpdatedAt, n.level(), n.Report, n.Weather)

	const id = `(SELECT id FROM geo_notices WHERE source_key = $1 AND external_id = $2)`
	batch.Queue(`DELETE FROM geo_notice_areas WHERE notice_id = `+id, source, e.ID)
	for _, a := range n.Areas {
		geom, err := wkb.Marshal(a.Geometry)
		if err != nil {
			return err
		}
		// Areas can cross themselves; tiles need valid ones.
		batch.Queue(`
			INSERT INTO geo_notice_areas (notice_id, geom, symbol, region, names, elevation)
			SELECT `+id+`, CASE WHEN $8::jsonb IS NOT NULL THEN CASE WHEN ST_IsValid(g) THEN g END WHEN ST_Dimension(g) = 2 THEN ST_CollectionExtract(ST_MakeValid(g), 3) ELSE g END,
			       CASE WHEN $8::jsonb IS NOT NULL THEN ST_PointOnSurface(g) ELSE ST_SetSRID(ST_MakePoint($4, $5), 4326) END, nullif($6, ''), $7, $8
			FROM (SELECT ST_GeomFromWKB($3::bytea, 4326) AS g) AS area`,
			source, e.ID, geom, a.Symbol.Lon(), a.Symbol.Lat(), a.Region, a.Names, a.Elevation)
	}
	batch.Queue(`DELETE FROM geo_notice_ways WHERE notice_id = `+id, source, e.ID)
	for i, w := range n.Ways {
		batch.Queue(`
			INSERT INTO geo_notice_ways (notice_id, position, way_id, start_share, end_share)
			VALUES (`+id+`, $3, $4, $5, $6)`, source, e.ID, i, w.ID, w.Start, w.End)
	}
	return nil
}
