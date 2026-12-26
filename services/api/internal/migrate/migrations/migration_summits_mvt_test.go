package migrations_test

import (
	"context"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protowire"
	"gopkg.in/yaml.v3"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// martinConfigPath is the tile server config, relative to this package directory.
const martinConfigPath = "../../../../martin/config.yaml"

func findSummitsMvtMigrationFiles(t *testing.T) (upPath, downPath string) {
	t.Helper()
	upMatches, err := filepath.Glob("*_summits_mvt.up.sql")
	if err != nil {
		t.Fatalf("glob up.sql: %v", err)
	}
	if len(upMatches) != 1 {
		t.Fatalf("expected 1 *_summits_mvt.up.sql file, got %v", upMatches)
	}
	downMatches, err := filepath.Glob("*_summits_mvt.down.sql")
	if err != nil {
		t.Fatalf("glob down.sql: %v", err)
	}
	if len(downMatches) != 1 {
		t.Fatalf("expected 1 *_summits_mvt.down.sql file, got %v", downMatches)
	}
	return upMatches[0], downMatches[0]
}

type martinFunctionSource struct {
	Schema   string `yaml:"schema"`
	Function string `yaml:"function"`
}

func readMartinFunctionSources(t *testing.T) map[string]martinFunctionSource {
	t.Helper()
	raw, err := os.ReadFile(martinConfigPath)
	if err != nil {
		t.Fatalf("read %s: %v", martinConfigPath, err)
	}
	var cfg struct {
		Postgres struct {
			Functions map[string]martinFunctionSource `yaml:"functions"`
		} `yaml:"postgres"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v", martinConfigPath, err)
	}
	return cfg.Postgres.Functions
}

// TestMigration_SummitsMvt_MartinFunctionSourcesExist checks that every
// function tile source published by the tile server is created by a
// migration, and that the map's summit overlay source is among them.
func TestMigration_SummitsMvt_MartinFunctionSourcesExist(t *testing.T) {
	sources := readMartinFunctionSources(t)

	summits, ok := sources["summits"]
	if !ok {
		t.Fatalf("tile server config has no 'summits' function source; the map summit overlay requests /summits/{z}/{x}/{y}")
	}
	if summits.Function != "summits_mvt" {
		t.Fatalf("'summits' source must use summits_mvt, got %q", summits.Function)
	}

	upFiles, err := filepath.Glob("*.up.sql")
	if err != nil {
		t.Fatalf("glob up migrations: %v", err)
	}
	var allUp strings.Builder
	for _, f := range upFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		allUp.Write(b)
		allUp.WriteByte('\n')
	}
	for name, src := range sources {
		re := regexp.MustCompile(`(?i)CREATE\s+(OR\s+REPLACE\s+)?FUNCTION\s+(public\.)?` + regexp.QuoteMeta(src.Function) + `\s*\(`)
		if !re.MatchString(allUp.String()) {
			t.Errorf("tile source %q uses function %q, which no migration creates", name, src.Function)
		}
	}
}

func TestMigration_SummitsMvt_SQLStructure(t *testing.T) {
	upPath, downPath := findSummitsMvtMigrationFiles(t)
	upBytes, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read %s: %v", upPath, err)
	}
	downBytes, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read %s: %v", downPath, err)
	}
	for _, needle := range []string{
		"CREATE OR REPLACE FUNCTION summits_mvt(",
		"ST_AsMVT(tile, 'summits', 4096, 'geom')",
		"AS visited",
		"ST_PointOnSurface(p.geom)",
		"p.category AS kind",
	} {
		if !strings.Contains(string(upBytes), needle) {
			t.Fatalf("%s missing %q", upPath, needle)
		}
	}
	if !strings.Contains(string(downBytes), "DROP FUNCTION IF EXISTS summits_mvt(INTEGER, INTEGER, INTEGER, JSON)") {
		t.Fatalf("%s must drop summits_mvt", downPath)
	}
}

// mvtFeatureProps decodes the named layer of a vector tile and returns the
// properties of each feature. Only the value types the summit layer uses
// (string, float, double, integers, bool) are decoded.
func mvtFeatureProps(t *testing.T, tile []byte, layerName string) []map[string]any {
	t.Helper()
	fail := func(what string) { t.Fatalf("decode vector tile: malformed %s", what) }

	type rawLayer struct {
		name     string
		keys     []string
		values   []any
		features [][]uint64
	}
	parseValue := func(b []byte) any {
		var v any
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				fail("value tag")
			}
			b = b[n:]
			switch {
			case num == 1 && typ == protowire.BytesType:
				s, m := protowire.ConsumeString(b)
				if m < 0 {
					fail("string value")
				}
				v, b = s, b[m:]
			case num == 2 && typ == protowire.Fixed32Type:
				f, m := protowire.ConsumeFixed32(b)
				if m < 0 {
					fail("float value")
				}
				v, b = float64(math.Float32frombits(f)), b[m:]
			case num == 3 && typ == protowire.Fixed64Type:
				f, m := protowire.ConsumeFixed64(b)
				if m < 0 {
					fail("double value")
				}
				v, b = math.Float64frombits(f), b[m:]
			case typ == protowire.VarintType:
				u, m := protowire.ConsumeVarint(b)
				if m < 0 {
					fail("varint value")
				}
				switch num {
				case 4:
					v = int64(u)
				case 5:
					v = u
				case 6:
					v = protowire.DecodeZigZag(u)
				case 7:
					v = u != 0
				}
				b = b[m:]
			default:
				m := protowire.ConsumeFieldValue(num, typ, b)
				if m < 0 {
					fail("value field")
				}
				b = b[m:]
			}
		}
		return v
	}
	parseFeatureTags := func(b []byte) []uint64 {
		var tags []uint64
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				fail("feature tag")
			}
			b = b[n:]
			if num == 2 && typ == protowire.BytesType {
				packed, m := protowire.ConsumeBytes(b)
				if m < 0 {
					fail("feature tags")
				}
				for len(packed) > 0 {
					u, k := protowire.ConsumeVarint(packed)
					if k < 0 {
						fail("feature tag varint")
					}
					tags = append(tags, u)
					packed = packed[k:]
				}
				b = b[m:]
				continue
			}
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				fail("feature field")
			}
			b = b[m:]
		}
		return tags
	}
	parseLayer := func(b []byte) rawLayer {
		var l rawLayer
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				fail("layer tag")
			}
			b = b[n:]
			if typ == protowire.BytesType && num >= 1 && num <= 4 {
				payload, m := protowire.ConsumeBytes(b)
				if m < 0 {
					fail("layer field")
				}
				switch num {
				case 1:
					l.name = string(payload)
				case 2:
					l.features = append(l.features, parseFeatureTags(payload))
				case 3:
					l.keys = append(l.keys, string(payload))
				case 4:
					l.values = append(l.values, parseValue(payload))
				}
				b = b[m:]
				continue
			}
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				fail("layer field")
			}
			b = b[m:]
		}
		return l
	}

	var out []map[string]any
	found := false
	for b := tile; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			fail("tile tag")
		}
		b = b[n:]
		if num == 3 && typ == protowire.BytesType {
			payload, m := protowire.ConsumeBytes(b)
			if m < 0 {
				fail("layer")
			}
			b = b[m:]
			l := parseLayer(payload)
			if l.name != layerName {
				continue
			}
			found = true
			for _, tags := range l.features {
				props := map[string]any{}
				for i := 0; i+1 < len(tags); i += 2 {
					k, v := int(tags[i]), int(tags[i+1])
					if k >= len(l.keys) || v >= len(l.values) {
						fail("feature tag index")
					}
					props[l.keys[k]] = l.values[v]
				}
				out = append(out, props)
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			fail("tile field")
		}
		b = b[m:]
	}
	if !found && len(tile) > 0 {
		t.Fatalf("vector tile has no %q layer", layerName)
	}
	return out
}

func TestMigration_SummitsMvt_LiveMVT(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	upPath, downPath := findSummitsMvtMigrationFiles(t)
	upBytes, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read %s: %v", upPath, err)
	}
	downBytes, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read %s: %v", downPath, err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Synthetic users: one with visits, one without.
	visitorID := uuid.NewString()
	otherID := uuid.NewString()
	activityID := uuid.NewString()
	for _, id := range []string{visitorID, otherID} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			id, "summits-"+id[:8], "summits-"+id[:8]+"@example.com",
		); err != nil {
			t.Fatalf("insert synthetic user: %v", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at)
		 VALUES ($1, $2, 'hiking', NOW())`,
		activityID, visitorID,
	); err != nil {
		t.Fatalf("insert synthetic activity: %v", err)
	}

	// Synthetic POIs around one z14 tile: two named summits, a visited pass, a
	// polygon summit, a summit just outside the tile (inside the tile buffer),
	// one unnamed summit, and a non-summit POI. OSM ids are far outside real
	// ranges.
	const (
		visitedOsmID   = int64(990000000001)
		unvisitedOsmID = int64(990000000002)
		passOsmID      = int64(990000000005)
	)
	if _, err := tx.Exec(ctx,
		`INSERT INTO osm_pois (id, osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		 (990000000001, $1, 'N', 'Synthetic Summit Visited',   'summit',     'peak',       'peak', 2001, ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326)),
		 (990000000002, $2, 'N', 'Synthetic Summit Unvisited', 'summit',     'peak',       'peak', 2002, ST_SetSRID(ST_MakePoint(10.0110, 47.0110), 4326)),
		 (990000000003, 990000000003, 'N', NULL,               'summit',     'peak',       'peak', 2003, ST_SetSRID(ST_MakePoint(10.0115, 47.0115), 4326)),
		 (990000000004, 990000000004, 'N', 'Synthetic Hut',    'gastronomy', 'restaurant', NULL,   NULL, ST_SetSRID(ST_MakePoint(10.0120, 47.0120), 4326)),
		 (990000000005, $3, 'N', 'Synthetic Pass Visited',     'pass',       'highway',    'road', 1801, ST_SetSRID(ST_MakePoint(10.0125, 47.0112), 4326)),
		 (990000000006, 990000000006, 'W', 'Synthetic Summit Area', 'summit', 'natural',   'peak', 2006, ST_SetSRID(ST_MakeEnvelope(10.0130, 47.0125, 10.0140, 47.0135), 4326)),
		 (990000000007, 990000000007, 'N', 'Synthetic Summit Buffer', 'summit', 'natural', 'peak', 2007, ST_SetSRID(ST_MakePoint(10.0197, 47.0112), 4326))`,
		visitedOsmID, unvisitedOsmID, passOsmID,
	); err != nil {
		t.Fatalf("insert synthetic osm_pois: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id) VALUES
		 ($1, 'summit', 'Synthetic Summit Visited', 'N', $2),
		 ($1, 'pass',   'Synthetic Pass Visited',   'N', $3)`,
		activityID, visitedOsmID, passOsmID,
	); err != nil {
		t.Fatalf("insert synthetic geo tags: %v", err)
	}

	// Re-executing up.sql must be safe while the migration is applied.
	if _, err := tx.Exec(ctx, string(upBytes)); err != nil {
		t.Fatalf("re-exec up.sql idempotency: %v", err)
	}

	type poi struct {
		kind    string
		visited bool
	}
	z := 14
	tileX, tileY := lonLatToTile(10.0112, 47.0112, z)
	poisFor := func(zoom, x, y int, params string) map[string]poi {
		t.Helper()
		var mvt []byte
		if err := tx.QueryRow(ctx,
			`SELECT summits_mvt($1, $2, $3, $4::json)`, zoom, x, y, params,
		).Scan(&mvt); err != nil {
			t.Fatalf("call summits_mvt(%s): %v", params, err)
		}
		got := map[string]poi{}
		for _, props := range mvtFeatureProps(t, mvt, "summits") {
			name, _ := props["name"].(string)
			v, ok := props["visited"].(bool)
			if !ok {
				t.Fatalf("POI %q has no boolean visited property: %v", name, props)
			}
			kind, ok := props["kind"].(string)
			if !ok {
				t.Fatalf("POI %q has no string kind property: %v", name, props)
			}
			if _, dup := got[name]; dup {
				t.Fatalf("POI %q rendered more than once", name)
			}
			got[name] = poi{kind: kind, visited: v}
		}
		return got
	}
	assertPOIs := func(label string, got, want map[string]poi) {
		t.Helper()
		if len(got) != len(want) {
			names := make([]string, 0, len(got))
			for n := range got {
				names = append(names, n)
			}
			sort.Strings(names)
			t.Fatalf("%s: expected POIs %v, got %v", label, want, names)
		}
		for name, w := range want {
			if g, ok := got[name]; !ok || g != w {
				t.Fatalf("%s: POI %q = %+v (present=%v), want %+v", label, name, g, ok, w)
			}
		}
	}
	visitorWant := map[string]poi{
		"Synthetic Summit Visited":   {"summit", true},
		"Synthetic Summit Unvisited": {"summit", false},
		"Synthetic Pass Visited":     {"pass", true},
		"Synthetic Summit Area":      {"summit", false},
		"Synthetic Summit Buffer":    {"summit", false},
	}
	noVisitsWant := map[string]poi{
		"Synthetic Summit Visited":   {"summit", false},
		"Synthetic Summit Unvisited": {"summit", false},
		"Synthetic Pass Visited":     {"pass", false},
		"Synthetic Summit Area":      {"summit", false},
		"Synthetic Summit Buffer":    {"summit", false},
	}

	assertPOIs("visitor", poisFor(z, tileX, tileY, `{"user_id":"`+visitorID+`"}`), visitorWant)
	assertPOIs("other user", poisFor(z, tileX, tileY, `{"user_id":"`+otherID+`"}`), noVisitsWant)
	assertPOIs("no user", poisFor(z, tileX, tileY, `{}`), noVisitsWant)
	// A malformed id is treated as no user instead of raising a cast error.
	assertPOIs("malformed user", poisFor(z, tileX, tileY, `{"user_id":"not-a-uuid"}`), noVisitsWant)
	assertPOIs("blank user", poisFor(z, tileX, tileY, `{"user_id":"  "}`), noVisitsWant)

	// The function as re-created by this migration's up.sql above serves
	// nothing below zoom 10. A later migration serves the user's visited POIs
	// from zoom 7 (TestMigration_SummitsMvtVisitedLowZoom_TwoUsers).
	lowX, lowY := lonLatToTile(10.0112, 47.0112, 9)
	if got := poisFor(9, lowX, lowY, `{"user_id":"`+visitorID+`"}`); len(got) != 0 {
		t.Fatalf("z9 (initial definition): expected an empty tile, got %v", got)
	}
	midX, midY := lonLatToTile(10.0112, 47.0112, 10)
	if got := poisFor(10, midX, midY, `{"user_id":"`+visitorID+`"}`); len(got) == 0 {
		t.Fatalf("z10: expected POIs, got an empty tile")
	}

	// down -> up roundtrip inside the rolled-back transaction.
	var regproc *string
	for range 2 {
		if _, err := tx.Exec(ctx, string(downBytes)); err != nil {
			t.Fatalf("exec down.sql: %v", err)
		}
	}
	if err := tx.QueryRow(ctx,
		`SELECT to_regprocedure('summits_mvt(integer,integer,integer,json)')::text`,
	).Scan(&regproc); err != nil {
		t.Fatalf("lookup summits_mvt after down: %v", err)
	}
	if regproc != nil {
		t.Fatalf("summits_mvt still exists after down migration")
	}
	if _, err := tx.Exec(ctx, string(upBytes)); err != nil {
		t.Fatalf("exec up.sql roundtrip: %v", err)
	}
	assertPOIs("visitor after roundtrip", poisFor(z, tileX, tileY, `{"user_id":"`+visitorID+`"}`), visitorWant)
}

// TestMigration_SummitsMvt_MartinFunctionSourcesCallable checks against the
// migrated database that every function tile source published by the tile
// server resolves to an existing function that can serve a tile.
func TestMigration_SummitsMvt_MartinFunctionSourcesCallable(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	for name, src := range readMartinFunctionSources(t) {
		schema := src.Schema
		if schema == "" {
			schema = "public"
		}
		qualified := pgx.Identifier{schema, src.Function}.Sanitize()

		var regproc *string
		if err := pool.QueryRow(ctx,
			`SELECT to_regprocedure($1)::text`, qualified+"(integer,integer,integer,json)",
		).Scan(&regproc); err != nil {
			t.Fatalf("lookup %s for source %q: %v", qualified, name, err)
		}
		if regproc == nil {
			t.Errorf("tile source %q: function %s(integer,integer,integer,json) does not exist in the migrated database", name, qualified)
			continue
		}

		if _, err := pool.Exec(ctx, `SELECT `+qualified+`(14, 0, 0, '{}'::json)`); err != nil {
			t.Errorf("tile source %q: calling %s failed: %v", name, qualified, err)
		}
	}
}

type martinTableSource struct {
	Schema string `yaml:"schema"`
	Table  string `yaml:"table"`
}

// martinSourceNames returns every tile source name published by the tile
// server config (function and table sources).
func martinSourceNames(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(martinConfigPath)
	if err != nil {
		t.Fatalf("read %s: %v", martinConfigPath, err)
	}
	var cfg struct {
		Postgres struct {
			Functions map[string]martinFunctionSource `yaml:"functions"`
			Tables    map[string]martinTableSource    `yaml:"tables"`
		} `yaml:"postgres"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v", martinConfigPath, err)
	}
	names := map[string]bool{}
	for n := range cfg.Postgres.Functions {
		names[n] = true
	}
	for n := range cfg.Postgres.Tables {
		names[n] = true
	}
	return names
}

// TestMartinSources_FrontendRequestsArePublished checks that every tile source
// the frontend requests from the tile server is published by the tile server
// config. It does not need a database.
func TestMartinSources_FrontendRequestsArePublished(t *testing.T) {
	const frontendSrc = "../../../../../frontend/src"
	if _, err := os.Stat(frontendSrc); err != nil {
		t.Skipf("frontend sources not available: %v", err)
	}
	published := martinSourceNames(t)

	// `${martinBase}/<name>/{z}...` and `buildTileUrl('<name>', ...)`.
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`\$\{(?:martinBase|MARTIN_BASE|tileBase)\}/([A-Za-z0-9_]+)/`),
		regexp.MustCompile(`buildTileUrl\(\s*'([A-Za-z0-9_]+)'`),
	}
	requested := map[string][]string{}
	err := filepath.WalkDir(frontendSrc, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (!strings.HasSuffix(path, ".ts") && !strings.HasSuffix(path, ".tsx")) ||
			strings.HasSuffix(path, ".test.ts") || strings.HasSuffix(path, ".test.tsx") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, re := range patterns {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				requested[m[1]] = append(requested[m[1]], path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", frontendSrc, err)
	}
	if len(requested) == 0 {
		t.Fatalf("found no tile source requests in %s; the request patterns need updating", frontendSrc)
	}
	for name, files := range requested {
		if name == "catalog" {
			continue
		}
		if !published[name] {
			t.Errorf("frontend requests tile source %q (%v), which services/martin/config.yaml does not publish", name, files)
		}
	}
}
