package dataimport

import (
	"context"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func importedUserMapLayerLabelsPeaks(t *testing.T, columns []string, row map[string]any) bool {
	t.Helper()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	row["user_id"] = sourceUserID

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_map_layers": columns},
		extraFiles: map[string][]byte{
			"data/user_map_layers.json": mustMarshalJSON(t, []map[string]any{row}),
		},
	})

	eng := newEngine(pool)
	if _, err := eng.RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var v bool
	if err := pool.QueryRow(context.Background(), `
		SELECT labels_peaks FROM user_map_layers WHERE user_id = $1 AND name = $2
	`, userID, row["name"]).Scan(&v); err != nil {
		t.Fatalf("read imported user map layer: %v", err)
	}
	return v
}

func TestImportUserMapLayerPreservesLabelsPeaks(t *testing.T) {
	got := importedUserMapLayerLabelsPeaks(t,
		[]string{"id", "user_id", "role", "name", "source_kind", "url_template", "labels_peaks"},
		map[string]any{
			"id":           1,
			"role":         "base",
			"name":         "Synthetic Labelled Base",
			"source_kind":  "raster_tiles",
			"url_template": "https://203.0.113.10/{z}/{x}/{y}.png",
			"labels_peaks": true,
		})
	if !got {
		t.Fatalf("labels_peaks = false, want true")
	}
}

// An export written before the column existed imports with the default.
func TestImportUserMapLayerDefaultsMissingLabelsPeaks(t *testing.T) {
	got := importedUserMapLayerLabelsPeaks(t,
		[]string{"id", "user_id", "role", "name", "source_kind", "url_template"},
		map[string]any{
			"id":           1,
			"role":         "base",
			"name":         "Synthetic Older Base",
			"source_kind":  "raster_tiles",
			"url_template": "https://203.0.113.10/{z}/{x}/{y}.png",
		})
	if got {
		t.Fatalf("labels_peaks = true, want default false")
	}
}

// Tile size and area are imported, invalid ones skip the layer, and an export
// written before the columns existed gets the defaults.
func TestImportUserMapLayerTileSizeAndArea(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	added := []string{"tile_size", "bounds_west", "bounds_south", "bounds_east", "bounds_north"}
	type layer struct {
		id     int
		name   string
		values []any // of the added columns
	}
	runImport := func(columns []string, layers ...layer) []string {
		t.Helper()
		sourceUserID := uuid.New().String()
		var rows []map[string]any
		for _, l := range layers {
			row := map[string]any{
				"id": l.id, "user_id": sourceUserID, "role": "overlay", "name": l.name,
				"source_kind": "raster_tiles", "url_template": "https://203.0.113.10/{z}/{x}/{y}.png",
			}
			for i, value := range l.values {
				row[added[i]] = value
			}
			rows = append(rows, row)
		}
		zipPath := buildExportZip(t, zipBuildOpts{
			sourceUserID: sourceUserID,
			columns:      map[string][]string{"user_map_layers": columns},
			extraFiles:   map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
		})
		res, err := newEngine(pool).RunImport(context.Background(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
		if err != nil {
			t.Fatalf("RunImport: %v", err)
		}
		return res.Warnings
	}
	columns := []string{"id", "user_id", "role", "name", "source_kind", "url_template"}
	runImport(columns, layer{1, "Synthetic Older", nil})
	warnings := strings.Join(runImport(append(columns, added...),
		layer{2, "Synthetic Area", []any{512, 10.5, 47, 12, 48.25}},
		layer{3, "Synthetic No Area", []any{256, nil, nil, nil, nil}},
		layer{4, "Synthetic Tile Size", []any{300, nil, nil, nil, nil}},
		layer{5, "Synthetic Half Area", []any{256, 10, nil, 12, nil}},
		layer{6, "Synthetic Wrong Area", []any{256, 12, 47, 10, 48}},
	), "\n")
	for _, want := range []string{"skipped (invalid tile_size", "skipped (invalid bounds_south", "skipped (invalid bounds_west"} {
		if strings.Count(warnings, want) != 1 {
			t.Errorf("warnings %q do not contain %q once", warnings, want)
		}
	}

	var got string
	if err := pool.QueryRow(context.Background(), `
		SELECT string_agg(concat_ws(' ', name, tile_size, bounds_west, bounds_south, bounds_east, bounds_north), '; ' ORDER BY name)
		FROM user_map_layers WHERE user_id = $1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "Synthetic Area 512 10.5 47 12 48.25; Synthetic No Area 256; Synthetic Older 256"; got != want {
		t.Errorf("imported %q, want %q", got, want)
	}
}

// Imported layers pass the same address checks as layers saved through the
// API; a layer that fails them is skipped and reported, the others import.
func TestImportUserMapLayerChecksAddresses(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	layer := func(id int, name, kind string, extra map[string]any) map[string]any {
		row := map[string]any{"id": id, "user_id": sourceUserID, "role": "overlay", "name": name, "source_kind": kind}
		maps.Copy(row, extra)
		return row
	}
	rows := []map[string]any{
		layer(1, "Synthetic Valid", "raster_tiles", map[string]any{
			"url_template": "https://203.0.113.10/{z}/{x}/{y}.png",
			"attribution":  `<a href="https://203.0.113.10/">Tiles</a><script>alert(1)</script>`,
		}),
		layer(2, "Synthetic Plain HTTP", "raster_tiles", map[string]any{"url_template": "http://203.0.113.10/{z}/{x}/{y}.png"}),
		layer(3, "Synthetic Private", "raster_tiles", map[string]any{"url_template": "https://10.0.0.1/{z}/{x}/{y}.png"}),
		layer(4, "Synthetic Plain Style", "vector_style", map[string]any{"style_url": "http://203.0.113.10/style.json"}),
		layer(5, "Synthetic Style", "vector_style", map[string]any{"style_url": "https://203.0.113.10/style.json"}),
		// ".invalid" never resolves (RFC 2606): imported with a warning.
		layer(6, "Synthetic Unresolvable", "raster_tiles", map[string]any{"url_template": "https://tiles.example.invalid/{z}/{x}/{y}.png"}),
		layer(7, "Synthetic Blocked Name", "raster_tiles", map[string]any{"url_template": "https://localhost/{z}/{x}/{y}.png"}),
		layer(8, "Synthetic Two Lists", "raster_tiles", map[string]any{"url_template": "https://203.0.113.10/{switch:a,b}/{switch:c,d}/{z}/{x}/{y}.png"}),
		layer(9, "Synthetic Credentials", "raster_tiles", map[string]any{"url_template": "https://user:secret@203.0.113.10/{z}/{x}/{y}.png"}),
		layer(10, "Synthetic Extent", "raster_tiles", map[string]any{"url_template": "https://203.0.113.10/wms?CRS=EPSG:3857&BBOX={bbox-epsg-3857}"}),
		layer(11, "Synthetic Swapped Zoom", "raster_tiles", map[string]any{
			"url_template": "https://203.0.113.10/{z}/{x}/{y}.png", "min_zoom": 12, "max_zoom": 4,
		}),
		layer(12, " Synthetic Zoom ", "vector_style", map[string]any{
			"url_template": "", "style_url": " https://203.0.113.10/style.json ", "min_zoom": 4, "max_zoom": 12,
		}),
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns: map[string][]string{
			"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template", "style_url", "attribution", "min_zoom", "max_zoom"},
		},
		extraFiles: map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})

	res, err := newEngine(pool).RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	got, err := pool.Query(context.Background(),
		`SELECT name, COALESCE(attribution, '') FROM user_map_layers WHERE user_id = $1 ORDER BY name`, userID)
	if err != nil {
		t.Fatalf("read imported layers: %v", err)
	}
	defer got.Close()
	var names []string
	for got.Next() {
		var name, attribution string
		if err := got.Scan(&name, &attribution); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		if strings.Contains(attribution, "<script") {
			t.Errorf("%s: attribution not sanitized: %q", name, attribution)
		}
	}
	if strings.Join(names, ",") != "Synthetic Extent,Synthetic Style,Synthetic Two Lists,Synthetic Unresolvable,Synthetic Valid,Synthetic Zoom" {
		t.Errorf("imported layers = %v, want Synthetic Extent, Style, Two Lists, Unresolvable, Valid and Zoom", names)
	}

	var normalized bool
	if err := pool.QueryRow(context.Background(), `
		SELECT url_template IS NULL AND style_url = 'https://203.0.113.10/style.json' AND min_zoom = 4 AND max_zoom = 12
		FROM user_map_layers WHERE user_id = $1 AND name = 'Synthetic Zoom'
	`, userID).Scan(&normalized); err != nil || !normalized {
		t.Errorf("Synthetic Zoom: normalized %t, %v", normalized, err)
	}

	var warnings []string
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, "table user_map_layers ") {
			warnings = append(warnings, w)
		}
	}
	if len(warnings) != 7 {
		t.Fatalf("user_map_layers warnings = %q, want 7", warnings)
	}
	for i, want := range []string{
		"row 1: skipped (invalid proxy_through_backend",
		"row 2: skipped (invalid proxy_through_backend",
		"row 3: skipped (invalid style_url",
		"row 5: imported, but the address could not be checked (url_template)",
		"row 6: skipped (invalid url_template",
		"row 8: skipped (invalid url_template",
		"row 10: skipped (invalid min_zoom",
	} {
		if !strings.Contains(warnings[i], want) {
			t.Errorf("warning %d = %q, want it to contain %q", i, warnings[i], want)
		}
	}
	if !strings.Contains(warnings[0], "address with http") {
		t.Errorf("plain http warning should name http: %q", warnings[0])
	}
	if strings.Contains(warnings[5], "secret") {
		t.Errorf("warning repeats the password: %q", warnings[5])
	}
}

// Each host is looked up once per import, and after a lookup timed out the
// import looks up no further hosts: those layers are imported with a warning
// that names only the field.
func TestImportUserMapLayerLookupsWithoutDNS(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	var lookups []string
	eng := newEngine(pool)
	eng.lookupLayerHost = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if ctx.Err() != nil {
			t.Errorf("lookup of %s with a finished context", host)
		}
		lookups = append(lookups, host)
		if host == "slow.example.org" {
			return nil, &net.DNSError{Err: "i/o timeout", Name: host, Server: "192.0.2.53:53", IsTimeout: true}
		}
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
	}
	row := func(id int, host string) map[string]any {
		return map[string]any{
			"id": id, "user_id": sourceUserID, "role": "overlay", "name": "Synthetic Layer " + host + string(rune('A'+id)),
			"source_kind": "raster_tiles", "url_template": "https://" + host + "/{z}/{x}/{y}.png",
		}
	}
	rows := []map[string]any{
		row(1, "tiles.example.org"),
		row(2, "tiles.example.org"),
		row(3, "slow.example.org"),
		row(4, "other.example.org"),
		row(5, "tiles.example.org"),
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns: map[string][]string{
			"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template"},
		},
		extraFiles: map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})
	res, err := eng.RunImport(context.Background(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	if strings.Join(lookups, ",") != "tiles.example.org,slow.example.org" {
		t.Errorf("lookups = %v, want tiles.example.org once, then slow.example.org", lookups)
	}
	var imported int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_map_layers WHERE user_id = $1`, userID).Scan(&imported); err != nil {
		t.Fatal(err)
	}
	if imported != len(rows) {
		t.Errorf("imported %d layers, want %d", imported, len(rows))
	}
	var warnings []string
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, "table user_map_layers ") {
			warnings = append(warnings, w)
		}
	}
	want := []string{
		"table user_map_layers row 2: imported, but the address could not be checked (url_template)",
		"table user_map_layers row 3: imported, but the address could not be checked (url_template)",
	}
	if strings.Join(warnings, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings = %q, want %q", warnings, want)
	}
}

// Hosts that browsers read as a private address or as localhost are skipped
// like their plain form, without a lookup.
func TestImportUserMapLayerReadsHostsLikeBrowsers(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	eng := newEngine(pool)
	eng.lookupLayerHost = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		t.Errorf("unexpected lookup of %s", host)
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	hosts := []string{
		"127.1", "2130706433", "0x7f000001", "0177.0.0.1", "192.168.1",
		"127.0.0.1.", "localhost.", "tiles.localhost", "1.2.3.4.5",
	}
	var rows []map[string]any
	for i, host := range hosts {
		rows = append(rows, map[string]any{
			"id": i + 1, "user_id": sourceUserID, "role": "overlay", "name": "Synthetic Host " + host,
			"source_kind": "raster_tiles", "url_template": "https://" + host + "/{z}/{x}/{y}.png",
		})
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns: map[string][]string{
			"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template"},
		},
		extraFiles: map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})
	res, err := eng.RunImport(context.Background(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var imported int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_map_layers WHERE user_id = $1`, userID).Scan(&imported); err != nil {
		t.Fatal(err)
	}
	if imported != 0 {
		t.Errorf("imported %d layers, want none", imported)
	}
	skipped := 0
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, "table user_map_layers ") {
			// A map in the home network only needs the Skadia server to load it.
			field := "url_template"
			if strings.HasPrefix(w, "table user_map_layers row 4:") {
				field = "proxy_through_backend"
			}
			if !strings.Contains(w, "skipped (invalid "+field) {
				t.Errorf("warning %q: want a skip because of %s", w, field)
			}
			skipped++
		}
	}
	if skipped != len(hosts) {
		t.Errorf("%d skip warnings, want %d: %q", skipped, len(hosts), res.Warnings)
	}
}

// A layer that is loaded through the Skadia server keeps that only if this
// installation has opened its server. Otherwise the browser loads it, if it can.
func TestImportUserMapLayerThroughServer(t *testing.T) {
	pool := testDB(t)
	const (
		listed   = "http://192.168.1.50:8080/{z}/{x}/{y}.png"
		unlisted = "http://192.168.1.51/{z}/{x}/{y}.png"
		public   = "https://203.0.113.10/{z}/{x}/{y}.png"
		unknown  = "http://unknown.example.org/{z}/{x}/{y}.png"
	)
	target := func(_ context.Context, server model.TileServer) error {
		switch server.Host {
		case "192.168.1.50":
			return nil
		case "unknown.example.org":
			return model.ErrHostResolutionFailed
		}
		return model.ErrProxyTargetNotAllowed
	}
	const direct = "imported, but not loaded through Skadia"
	for name, tc := range map[string]struct {
		target   model.ProxyTargetCheck
		want     string
		warnings []string
	}{
		"with an opened server": {target, "Listed true; Public false; Unknown true", []string{"row 1: skipped (invalid url_template", "row 2: " + direct, "row 3: imported, but the address could not be checked (url_template)"}},
		"without any":           {nil, "Public false", []string{"row 0: skipped (invalid url_template", "row 1: skipped (invalid url_template", "row 2: " + direct, "row 3: skipped (invalid url_template"}},
	} {
		t.Run(name, func(t *testing.T) {
			userID, sourceUserID := createTestUser(t, pool), uuid.New().String()
			var rows []map[string]any
			for i, layer := range [][2]string{{"Listed", listed}, {"Unlisted", unlisted}, {"Public", public}, {"Unknown", unknown}} {
				rows = append(rows, map[string]any{
					"id": i + 1, "user_id": sourceUserID, "role": "overlay", "name": layer[0], "source_kind": "raster_tiles",
					"url_template": layer[1], "proxy_through_backend": true,
				})
			}
			zipPath := buildExportZip(t, zipBuildOpts{
				sourceUserID: sourceUserID,
				columns: map[string][]string{
					"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template", "proxy_through_backend"},
				},
				extraFiles: map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
			})
			eng := newEngine(pool)
			eng.MapLayerProxyTarget = tc.target
			res, err := eng.RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
			if err != nil {
				t.Fatalf("RunImport: %v", err)
			}
			var got string
			if err := pool.QueryRow(t.Context(), `
				SELECT string_agg(concat_ws(' ', name, proxy_through_backend::text), '; ' ORDER BY name)
				FROM user_map_layers WHERE user_id = $1`, userID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("imported %q, want %q", got, tc.want)
			}
			var warnings []string
			for _, w := range res.Warnings {
				if strings.HasPrefix(w, "table user_map_layers ") {
					warnings = append(warnings, w)
				}
			}
			if len(warnings) != len(tc.warnings) {
				t.Fatalf("warnings = %q, want %d", warnings, len(tc.warnings))
			}
			for i, want := range tc.warnings {
				if !strings.Contains(warnings[i], want) {
					t.Errorf("warning %d = %q, want it to contain %q", i, warnings[i], want)
				}
			}
		})
	}
}

// An export contains no key. A layer that needs one waits switched off for it,
// and one that somebody has written into the file is not stored.
func TestImportUserMapLayerWithKey(t *testing.T) {
	pool := testDB(t)
	const (
		listed = "http://192.168.1.50:8080/{z}/{x}/{y}.png"
		public = "https://203.0.113.10/{z}/{x}/{y}.png"
	)
	userID, sourceUserID := createTestUser(t, pool), uuid.New().String()
	var rows []map[string]any
	for i, layer := range []map[string]any{
		{"name": "Address", "url_template": listed + "?key={secret}"},
		{"name": "Header", "url_template": listed, "auth_header": "X-Api-Key"},
		{"name": "Without", "url_template": listed},
		{"name": "Elsewhere", "url_template": public, "auth_header": "X-Api-Key"},
		{"name": "Browser", "url_template": public + "?key={secret}", "proxy_through_backend": false},
		{"name": "Forbidden", "url_template": listed, "auth_header": "Cookie"},
	} {
		row := map[string]any{
			"id": i + 1, "user_id": sourceUserID, "role": "overlay", "source_kind": "raster_tiles", "enabled": true, "proxy_through_backend": true,
			"auth_header": nil, "auth_secret_enc": "smuggled", "auth_secret_origins": []string{"http://192.168.1.50:8080"}, "auth_secret": "smuggled",
		}
		maps.Copy(row, layer)
		rows = append(rows, row)
	}
	columns := slices.Collect(maps.Keys(rows[0]))
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_map_layers": columns},
		extraFiles:   map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})
	eng := newEngine(pool)
	eng.MapLayerProxyTarget = func(_ context.Context, server model.TileServer) error {
		if server.Host == "192.168.1.50" {
			return nil
		}
		return model.ErrProxyTargetNotAllowed
	}
	res, err := eng.RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var got string
	if err := pool.QueryRow(t.Context(), `
		SELECT string_agg(concat_ws(' ', name, enabled::text, auth_header, auth_secret_enc, auth_secret_origins::text), '; ' ORDER BY name)
		FROM user_map_layers WHERE user_id = $1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "Address false; Header false X-Api-Key; Without true"; got != want {
		t.Errorf("imported %q, want %q", got, want)
	}
	all := strings.Join(res.Warnings, "\n")
	for _, want := range []string{
		"row 0: imported switched off", "row 1: imported switched off", "row 3: skipped (invalid url_template",
		"row 4: skipped (invalid proxy_through_backend", "row 5: skipped (invalid auth_header",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings %q miss %q", res.Warnings, want)
		}
	}
	if strings.Contains(all, "row 2:") || strings.Contains(all, "smuggled") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// An overlay with a time keeps it, and one that breaks a rule about the time is
// skipped.
func TestImportUserMapLayerTime(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	const address = "https://203.0.113.10/wms?TIME={time}&BBOX={bbox-epsg-3857}"
	rows := []map[string]any{
		{"id": 1, "name": "Synthetic Rain", "role": "overlay", "time_mode": "wms"},
		{"id": 2, "name": "Synthetic Base", "role": "base", "time_mode": "wms"},
		{"id": 3, "name": "Synthetic Mismatch", "role": "overlay", "time_mode": "none"},
	}
	for _, row := range rows {
		row["user_id"], row["source_kind"], row["url_template"] = sourceUserID, "raster_tiles", address
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template", "time_mode"}},
		extraFiles:   map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})
	res, err := newEngine(pool).RunImport(context.Background(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if got := strings.Count(strings.Join(res.Warnings, "\n"), "skipped (invalid time_mode"); got != 2 {
		t.Errorf("%d layers skipped for their time, want 2: %q", got, res.Warnings)
	}
	var got string
	if err := pool.QueryRow(context.Background(), `
		SELECT string_agg(name || ' ' || time_mode || ' ' || url_template, '; ') FROM user_map_layers WHERE user_id = $1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "Synthetic Rain wms " + address; got != want {
		t.Errorf("imported %q, want %q", got, want)
	}
}

// A layer keeps its category. One from an archive without categories belongs to
// the others, and one with an unknown category is skipped.
func TestImportUserMapLayerCategory(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	importLayers := func(columns []string, rows []map[string]any) *ImportResult {
		t.Helper()
		for _, row := range rows {
			row["user_id"], row["role"], row["source_kind"] = sourceUserID, "overlay", "raster_tiles"
			row["url_template"] = "https://203.0.113.10/{z}/{x}/{y}.png"
		}
		zipPath := buildExportZip(t, zipBuildOpts{
			sourceUserID: sourceUserID,
			columns:      map[string][]string{"user_map_layers": append([]string{"id", "user_id", "role", "name", "source_kind", "url_template"}, columns...)},
			extraFiles:   map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
		})
		res, err := newEngine(pool).RunImport(context.Background(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
		if err != nil {
			t.Fatalf("RunImport: %v", err)
		}
		return res
	}
	res := importLayers([]string{"category"}, []map[string]any{
		{"id": 1, "name": "Synthetic Rain", "category": "weather"},
		{"id": 2, "name": "Synthetic Unknown", "category": "synthetic"},
	})
	if got := strings.Count(strings.Join(res.Warnings, "\n"), "skipped (invalid category"); got != 1 {
		t.Errorf("%d layers skipped for their category, want 1: %q", got, res.Warnings)
	}
	importLayers(nil, []map[string]any{{"id": 3, "name": "Synthetic Old"}})
	var got string
	if err := pool.QueryRow(context.Background(), `
		SELECT string_agg(name || ' ' || category, '; ' ORDER BY name) FROM user_map_layers WHERE user_id = $1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "Synthetic Old other; Synthetic Rain weather"; got != want {
		t.Errorf("imported %q, want %q", got, want)
	}
}

// The limit of the API also holds for an import. Layers the account already has
// do not need room, and the first ones of the export are kept.
func TestImportUserMapLayerLimit(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	store := newImportSettingsStore(t, pool)
	setImportSetting(t, store, "library.user_map_layer_limit", "2")

	sourceUserID := uuid.New().String()
	var rows []map[string]any
	for i, name := range []string{"Synthetic One", "Synthetic Two", "Synthetic Three"} {
		rows = append(rows, map[string]any{
			"id": i + 1, "user_id": sourceUserID, "role": "overlay", "name": name,
			"source_kind": "raster_tiles", "url_template": "https://203.0.113.10/{z}/{x}/{y}.png",
		})
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_map_layers": {"id", "user_id", "role", "name", "source_kind", "url_template"}},
		extraFiles:   map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)},
	})
	eng := newEngine(pool)
	eng.SettingsStore = store
	for _, run := range []string{"first import", "again"} {
		res, err := eng.RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
		if err != nil {
			t.Fatalf("%s: %v", run, err)
		}
		const want = "map layer \"Synthetic Three\": skipped (the account has reached the limit of own map layers)"
		if len(res.Errors) != 0 || !slices.Equal(res.Warnings, []string{want}) {
			t.Errorf("%s: errors %v, warnings %q, want %q", run, res.Errors, res.Warnings, want)
		}
		var names []string
		if err := pool.QueryRow(t.Context(),
			`SELECT array_agg(name ORDER BY id) FROM user_map_layers WHERE user_id = $1`, userID).Scan(&names); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(names, []string{"Synthetic One", "Synthetic Two"}) {
			t.Errorf("%s: layers = %q", run, names)
		}
	}
}
