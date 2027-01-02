package geonotice

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"
)

// ErrWeatherChanged means that a client needs to renew its status before
// asking for more tiles or details.
var ErrWeatherChanged = errors.New("weather status changed")

type WeatherStatus struct {
	ServerTime time.Time       `json:"server_time"`
	TileState  string          `json:"tile_state"`
	Sources    []WeatherSource `json:"sources"`
}

type WeatherSource struct {
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	URL         string     `json:"url"`
	License     License    `json:"license"`
	Credit      string     `json:"credit"`
	Enabled     bool       `json:"enabled"`
	LastSuccess *time.Time `json:"last_success"`
	Produced    *time.Time `json:"produced"`
	Deadline    *time.Time `json:"deadline"`
	State       string     `json:"state"`
	Unmapped    int        `json:"unmapped"`
	// All start and end times, including those outside the current view.
	Changes []int64 `json:"changes"`
}

type weatherRow struct {
	WeatherSource
	changed                   time.Time
	reserved, loaded, failed  *time.Time
	revision, signal, problem string
}

func (w *weatherRow) state(s Source, now time.Time) string {
	switch {
	case !w.Enabled:
		return "disabled"
	case !s.weatherPermitted():
		return "license"
	case w.reserved != nil && w.reserved.After(w.changed) && !now.Before(w.reserved.Add(reservationLife)):
		return "interrupted"
	case w.failed != nil && w.failed.After(w.changed):
		return w.problem
	case w.loaded == nil || !w.loaded.After(w.changed) || w.LastSuccess == nil || w.Produced == nil:
		return "loading"
	case w.signal != snapshotSignal(*w.loaded):
		return "license"
	}
	deadline := w.LastSuccess.Add(s.StaleAfter)
	if limit := w.Produced.Add(maxProductionAge); limit.Before(deadline) {
		deadline = limit
	}
	if w.reserved != nil && w.reserved.Add(reservationLife).Before(deadline) {
		deadline = w.reserved.Add(reservationLife)
	}
	w.Deadline = &deadline
	if !now.Before(deadline) {
		return "stale"
	}
	return "ready"
}

func (s Source) weatherRow(ctx context.Context, tx pgx.Tx, now time.Time, changes bool) (weatherRow, error) {
	var w weatherRow
	w.Key, w.Name, w.URL, w.Credit = s.Key, s.Name, s.URL, s.Credit
	if len(s.Licenses) == 1 {
		w.License = s.Licenses[0].License
	}
	err := tx.QueryRow(ctx, `SELECT c.enabled,c.changed_at,s.reserved_at,s.loaded_from,s.failed_at,s.last_success_at,s.produced_at,
    coalesce(s.revision::text,''),coalesce(s.signal,''),coalesce(s.load_error,''),coalesce(s.unmapped,0)
    FROM geo_notice_switches c LEFT JOIN geo_notice_sources s USING(key) WHERE c.key=$1`, s.Key).
		Scan(&w.Enabled, &w.changed, &w.reserved, &w.loaded, &w.failed, &w.LastSuccess, &w.Produced, &w.revision, &w.signal, &w.problem, &w.Unmapped)
	if err != nil {
		return w, err
	}
	w.State = w.state(s, now)
	w.Changes = []int64{}
	if w.State != "ready" {
		w.Unmapped = 0
	} else if changes {
		err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT extract(epoch FROM t)::bigint FROM geo_notices n,
        LATERAL unnest(ARRAY[n.valid_from,n.valid_until]) t WHERE n.source_key=$1 ORDER BY 1)`, s.Key).Scan(&w.Changes)
		if err != nil {
			return w, err
		}
	}
	return w, nil
}

// weatherView binds the license, switch, freshness and content of every
// response to one snapshot. A 304 moves deadlines without evicting tiles.
func (r Reader) weatherView(ctx context.Context, state string, read func(pgx.Tx, Reader, time.Time) error) (WeatherStatus, error) {
	var out WeatherStatus
	err := pgx.BeginTxFunc(ctx, r.DB, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		now, err := dbTime(ctx, tx)
		if err != nil {
			return err
		}
		out.ServerTime = now
		visible := Reader{DB: r.DB}
		var revisions strings.Builder
		revisions.WriteString("weather ")
		for _, s := range r.Sources {
			w, err := s.weatherRow(ctx, tx, now, read == nil)
			if err != nil {
				return err
			}
			if w.State == "ready" {
				visible.Sources = append(visible.Sources, s)
				revisions.WriteString(s.Key)
				revisions.WriteByte(' ')
				revisions.WriteString(w.revision)
				revisions.WriteByte(',')
			}
			out.Sources = append(out.Sources, w.WeatherSource)
		}
		out.TileState = tileState(revisions.String())
		if read == nil {
			return nil
		}
		if state != out.TileState {
			return ErrWeatherChanged
		}
		if len(visible.Sources) == 0 {
			return nil
		}
		return read(tx, visible, now)
	})
	return out, err
}

func (r Reader) WeatherStatus(ctx context.Context) (WeatherStatus, error) {
	return r.weatherView(ctx, "", nil)
}

func (r Reader) WeatherTile(ctx context.Context, state string, z, x, y uint32) ([]byte, error) {
	var data []byte
	_, err := r.weatherView(ctx, state, func(tx pgx.Tx, v Reader, _ time.Time) error {
		near := tileBound(z, x, y)
		return tx.QueryRow(ctx, `WITH allowed AS (`+allowed+`),
    tile AS (SELECT ST_TileEnvelope($4,$5,$6) AS envelope),
    hit AS (
     SELECT n.source_key AS source,n.id,n.level,(n.weather->>'advance')::boolean AS advance,
            `+areaTileHits+`
     WHERE n.kind='weather'
    ),
    symbols AS (
      SELECT source,id,level,advance,"from",until,ST_AsMVTGeom(ST_Transform(symbol,3857),envelope,4096,0) geom FROM hit
    ),
    shapes AS (
      SELECT source,id,level,advance,"from",until,ST_AsMVTGeom(ST_Transform(geom,3857),envelope,4096,64) geom FROM hit
    )
    SELECT coalesce((SELECT ST_AsMVT(s,'symbols',4096,'geom') FROM symbols s WHERE geom IS NOT NULL),'')
       || coalesce((SELECT ST_AsMVT(s,'shapes',4096,'geom') FROM shapes s WHERE geom IS NOT NULL),'')`,
			v.allowedArgs(z, x, y, near.Min.Lon(), near.Min.Lat(), near.Max.Lon(), near.Max.Lat())...).Scan(&data)
	})
	return data, err
}

type WeatherDetail struct {
	ID         int64       `json:"id"`
	Source     string      `json:"source"`
	From       time.Time   `json:"from"`
	Until      time.Time   `json:"until"`
	Warning    Warning     `json:"warning"`
	Elevations []Elevation `json:"elevations"`
}

// WeatherAt also finds small areas lost to rounding on overview tiles.
// Group by notice so that touching parts never duplicate a warning.
func (r Reader) WeatherAt(ctx context.Context, state string, p orb.Point) ([]WeatherDetail, error) {
	result := []WeatherDetail{}
	_, err := r.weatherView(ctx, state, func(tx pgx.Tx, v Reader, now time.Time) error {
		var err error
		result, err = v.weatherDetails(ctx, tx, p, now)
		return err
	})
	return result, err
}

func (v Reader) weatherDetails(ctx context.Context, tx pgx.Tx, p orb.Point, now time.Time) ([]WeatherDetail, error) {
	rows, err := tx.Query(ctx, `WITH allowed AS (`+allowed+`)
    SELECT n.id,n.source_key,n.valid_from,n.valid_until,n.weather,jsonb_agg(DISTINCT a.elevation ORDER BY a.elevation)
    FROM geo_notice_areas a JOIN geo_notices n ON n.id=a.notice_id
    JOIN allowed USING(source_key,license_name,license_uri)
    WHERE n.kind='weather' AND n.valid_until>$6
     AND ST_Covers(a.geom,ST_SetSRID(ST_MakePoint($4,$5),4326))
    GROUP BY n.id ORDER BY n.id`, v.allowedArgs(p.Lon(), p.Lat(), now)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[WeatherDetail])
}

// SetWeatherEnabled is called only on the admin connection. Take the lock
// before reading the clock, including when a load is finishing concurrently.
func (r Reader) SetWeatherEnabled(ctx context.Context, key string, enabled bool) error {
	for _, s := range r.Sources {
		if s.Key == key {
			return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
				var old bool
				if err := tx.QueryRow(ctx, `SELECT enabled FROM geo_notice_switches WHERE key=$1 FOR UPDATE`, key).Scan(&old); err != nil || old == enabled {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE geo_notice_switches SET enabled=$2,changed_at=clock_timestamp() WHERE key=$1`, key, enabled)
				return err
			})
		}
	}
	return ErrNotFound
}
