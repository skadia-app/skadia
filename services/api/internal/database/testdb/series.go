package testdb

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ChunkNames lists children of public tables. With roles it selects only children with effective grants.
func ChunkNames(t testing.TB, tx pgx.Tx, parents, roles []string) []string {
	t.Helper()
	var chunks []string
	if err := tx.QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(i.inhrelid::regclass::text ORDER BY i.inhrelid::regclass::text), '{}')
		FROM pg_inherits AS i
		JOIN pg_class AS parent ON parent.oid = i.inhparent
		WHERE parent.relnamespace = 'public'::regnamespace AND parent.relname::text = ANY($1::text[])
		  AND ($2::name[] IS NULL OR EXISTS (
		      SELECT FROM unnest($2::name[]) AS r(role_name)
		      WHERE has_any_column_privilege(r.role_name, i.inhrelid, 'SELECT, INSERT, UPDATE, REFERENCES')
		         OR has_table_privilege(r.role_name, i.inhrelid, 'DELETE, TRUNCATE, TRIGGER, MAINTAIN')))`,
		parents, roles).Scan(&chunks); err != nil {
		t.Fatalf("list chunks: %v", err)
	}
	return chunks
}

// SeriesCatalog lists protected public time series and the roles of this installation.
func SeriesCatalog(t testing.TB, tx pgx.Tx) (tables, roles []string) {
	t.Helper()
	err := tx.QueryRow(t.Context(), `
		SELECT ARRAY(SELECT h.hypertable_name FROM timescaledb_information.hypertables h
			JOIN pg_class c ON c.oid=format('%I.%I',h.hypertable_schema,h.hypertable_name)::regclass
			WHERE h.hypertable_schema='public' AND c.relrowsecurity ORDER BY 1),
			ARRAY(SELECT rolname::text FROM pg_roles WHERE
				shobj_description(oid,'pg_authid')='Skadia database role for '||current_database() ORDER BY 1)`).Scan(&tables, &roles)
	if err != nil || len(tables) < 4 || len(roles) < 6 {
		t.Fatalf("time series and installation roles: %v %v (%v)", tables, roles, err)
	}
	return tables, roles
}

// SeriesGrantExceptions reports protected time series with whole-table grants
// and partitions with table or column grants.
func SeriesGrantExceptions(t testing.TB, tx pgx.Tx, tables, roles []string) []string {
	t.Helper()
	var whole []string
	err := tx.QueryRow(t.Context(), `
		SELECT ARRAY(SELECT DISTINCT relname::text FROM pg_class, unnest($2::name[]) AS r(role_name)
			WHERE relnamespace='public'::regnamespace AND relname=ANY($1::name[])
			AND has_table_privilege(role_name,oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN'))`, tables, roles).Scan(&whole)
	if err != nil {
		t.Fatal(err)
	}
	return append(whole, ChunkNames(t, tx, tables, roles)...)
}

// CheckSeriesGrants verifies effective privileges on protected time series and their children.
func CheckSeriesGrants(t testing.TB, tx pgx.Tx) {
	t.Helper()
	tables, roles := SeriesCatalog(t, tx)
	if got := SeriesGrantExceptions(t, tx, tables, roles); len(got) != 0 {
		t.Fatalf("expected column grants on protected time series only, got %v", got)
	}
}

// SeedSeries creates a row in each protected time series for an account with one activity.
func SeedSeries(t testing.TB, tx pgx.Tx, account, day string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO health_daily_summary(user_id,source_type,calendar_date) VALUES($1,'manual',$2::date)`, account, day)
	exec(`INSERT INTO health_snapshots(user_id,source_type,measured_at_utc,rmssd_ms) VALUES($1,'manual',$2::timestamptz,41)`, account, day)
	exec(`INSERT INTO health_hrv_night_values(user_id,source_type,ts,rmssd_ms) VALUES($1,'manual',$2::timestamptz,61)`, account, day)
	segment, version := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO segments(id,name,created_by,visibility) VALUES($1,'Synthetic climb',$2,'public')`, segment, account)
	exec(`INSERT INTO segment_versions(id,segment_id,version_number,track,valid_from)
		VALUES($1,$2,1,ST_GeomFromText('LINESTRING(1 1,1.01 1.01)',4326),CURRENT_DATE)`, version, segment)
	exec(`INSERT INTO segment_efforts(segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s)
		SELECT $1,$2,id,user_id,$3::timestamptz,180 FROM activities WHERE user_id=$4`, segment, version, day, account)
	exec(`INSERT INTO activity_lift_candidates(id,activity_id,started_at,ended_at,duration_s,ascent_m,confidence,segment_effort_id)
		SELECT gen_random_uuid(),activity_id,started_at,started_at+interval '3 minutes',180,120,'high',id
		FROM segment_efforts WHERE segment_id=$1`, segment)
}
