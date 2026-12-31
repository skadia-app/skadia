package osm

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsCorruptionError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"regular error", fmt.Errorf("something failed"), false},
		{"PgError non-corruption", &pgconn.PgError{Code: "42P10"}, false},
		{"PgError XX001 data_corrupted", &pgconn.PgError{Code: "XX001"}, true},
		{"PgError XX002 index_corrupted", &pgconn.PgError{Code: "XX002"}, true},
		{"wrapped PgError corruption", fmt.Errorf("clear osm_pois: %w", &pgconn.PgError{Code: "XX001"}), true},
		{"wrapped PgError non-corruption", fmt.Errorf("query failed: %w", &pgconn.PgError{Code: "23505"}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isCorruptionError(tt.err); got != tt.want {
				t.Errorf("isCorruptionError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExtractCorruptedRelation(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		schema, table string
		file          relationFile
	}{
		{"nil error", nil, "", "", relationFile{}},
		{"regular error", fmt.Errorf("something failed"), "", "", relationFile{}},
		{"PgError with schema and table", &pgconn.PgError{Code: "XX001", SchemaName: "public", TableName: "osm_boundaries"}, "public", "osm_boundaries", relationFile{}},
		{"PgError of a staging table", &pgconn.PgError{Code: "XX001", SchemaName: "staging_bavaria", TableName: "osm_ways"}, "staging_bavaria", "osm_ways", relationFile{}},
		{"PgError with table but no schema", &pgconn.PgError{Code: "XX001", TableName: "osm_ways"}, "", "", relationFile{}},
		{"PgError naming a data file", &pgconn.PgError{Code: "XX001", Message: "invalid page in block 7 of relation base/16384/24576"}, "", "", relationFile{filenode: 24576}},
		{"PgError naming a data file in quotes", &pgconn.PgError{Code: "XX001", Message: `invalid page in block 7 of relation "base/16384/24576"`}, "", "", relationFile{filenode: 24576}},
		{"data file in a tablespace", fmt.Errorf("import osm_ways: %w", &pgconn.PgError{Code: "XX001", Message: "invalid page in block 7 of relation pg_tblspc/16500/PG_17_202406281/16384/24576"}), "", "", relationFile{tablespace: 16500, filenode: 24576}},
		{"clear prefix", fmt.Errorf("clear osm_pois: %s", "some error"), "public", "osm_pois", relationFile{}},
		{"import prefix is ambiguous", fmt.Errorf("import osm_ways: %s", "some error"), "", "", relationFile{}},
		{"no matching prefix", fmt.Errorf("unknown error format"), "", "", relationFile{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema, table, file := extractCorruptedRelation(tt.err)
			if schema != tt.schema || table != tt.table || file != tt.file {
				t.Errorf("extractCorruptedRelation() = %q, %q, %+v; want %q, %q, %+v", schema, table, file, tt.schema, tt.table, tt.file)
			}
		})
	}
}
