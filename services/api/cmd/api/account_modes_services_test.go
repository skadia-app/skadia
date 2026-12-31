package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// modeServiceToken is the secret between the server and its ML service. The
// plan sends it as "service".
const modeServiceToken = "synthetic-service-token"

// modeServices stands in for the services the server asks for its answers:
// the tile server, which tells the account it was asked for, the ML service
// and those of modeOutside. It returns the environment that points a server
// to them, with a key for the secrets among its settings.
func modeServices(t *testing.T) []string {
	t.Helper()
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /catalog", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"tiles": map[string]any{"synthetic": map[string]string{"content_type": "application/x-protobuf"}}})
	})
	mux.HandleFunc("GET /synthetic/{z}/{x}/{y}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("synthetic tile for " + r.URL.Query().Get("user_id")))
	})
	mux.HandleFunc("GET /map/{z}/{x}/{y}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(modeImage())
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"access_token": "synthetic", "token_type": "Bearer"})
	})
	mux.HandleFunc("GET /oauth2/v2/userinfo", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"id": "synthetic", "email": "social@example.invalid", "verified_email": true, "name": "Synthetic guest"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"shadowfs": map[string]string{"status": "ready"}})
	})
	mux.HandleFunc("POST /embed/text", func(w http.ResponseWriter, _ *http.Request) {
		vector := make([]float32, ml.PhotoEmbeddingDim)
		vector[0] = 1
		answer(w, map[string]any{"embedding": vector})
	})
	mux.HandleFunc("GET /range/{prefix}", func(http.ResponseWriter, *http.Request) {}) // no password is known to be stolen
	for _, path := range []string{"/v1/archive", "/v1/forecast"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			hourly := map[string][]any{}
			for hour := range 24 {
				hourly["time"] = append(hourly["time"], fmt.Sprintf("%sT%02d:00", r.URL.Query().Get("start_date"), hour))
				hourly["temperature_2m"] = append(hourly["temperature_2m"], 12.5)
				hourly["weather_code"] = append(hourly["weather_code"], 3)
			}
			answer(w, map[string]any{"hourly": hourly})
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	// An archive in several parts has a manifest.
	return []string{"MAP_PROXY_ALLOWED_ENDPOINTS=" + modeMapServer, "GOOGLE_CLIENT_ID=synthetic-client", "GOOGLE_CLIENT_SECRET=synthetic-secret", "GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES=1", "ENCRYPTION_KEY=" + strings.Repeat("ab", 32), "MARTIN_URL=" + server.URL, "ML_SERVICE_URL=" + server.URL, "ML_CALLBACK_SECRET=" + modeServiceToken}
}

// modeMapServer is a map server in the network of the installation, as an
// administrator allows it.
const modeMapServer = "10.20.30.40:80"

// modeOutside are the services outside the installation that modeServices
// stands in for.
var modeOutside = []string{"api.pwnedpasswords.com", "archive-api.open-meteo.com", "historical-forecast-api.open-meteo.com",
	"oauth2.googleapis.com", "www.googleapis.com"}

// replaceModeServices runs in the program of the server. It leads what goes
// to a map server or to a service of modeOutside to modeServices, and
// shortens the time that uploads have to settle. Whatever else leaves this
// machine is refused and fails the run, because the answer of a real service
// differs between two servers. What does not use the default transport is
// noticed when it resolves a name.
func replaceModeServices() {
	uploadDebounce = 100 * time.Millisecond
	services, _ := url.Parse(os.Getenv("MARTIN_URL"))
	mapProxyDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, services.Host)
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if slices.Contains(modeOutside, host) {
			address = services.Host
		} else if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, refuseOutside(address)
		}
		return new(net.Dialer).DialContext(ctx, network, address)
	}
	transport := http.DefaultTransport.(*http.Transport)
	transport.DialContext, transport.DialTLSContext = dial, dial
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, refuseOutside("a name server")
	}}
}

// refuseOutside notes the attempt in the file that serveAccountChild keeps
// in the working directory of the server. A run with a note fails.
func refuseOutside(address string) error {
	err := fmt.Errorf("the plan has no stand-in for %s, see modeOutside", address)
	if notes, wrong := os.OpenFile("identity-reports", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); wrong == nil {
		_, _ = fmt.Fprintln(notes, err)
		_ = notes.Close()
	}
	return err
}

// writeModeFiles puts the smallest map data into the directory of the
// routing graph that lets the server answer: forest on one square degree,
// and a routing tile, which only has to be there. The archive is one that an
// older version left for media.sql.
func writeModeFiles(t *testing.T, root string) {
	t.Helper()
	core := orb.Bound{Min: orb.Point{1, 1}, Max: orb.Point{2, 2}}
	forest := coverage.NewGrid(core, 1000)
	for i := range forest.Data {
		forest.Data[i] = 80
	}
	if err := coverage.WriteTileGrids(&coverage.TileGrids{Layers: map[string]*coverage.CoverageGrid{coverage.LayerForest: forest}}, nil, filepath.Join(root, "routing", "coverage"), core, coverage.LayerForest); err != nil {
		t.Fatal(err)
	}
	tiles := filepath.Join(root, "routing", "tiles")
	for _, dir := range []string{tiles, filepath.Join(root, "hotfolder")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(tiles, "tile_synthetic.bin"), filepath.Join(root, "tmpdir", "skadia-export-synthetic.zip")} {
		if err := os.WriteFile(file, []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// modeImage is a small picture of one colour.
func modeImage() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 16, 16)))
	return b.Bytes()
}

// modeDatabases are the databases of the servers that run at the same time.
// Each holds the map data of maps.sql before a server starts, because the
// server remembers for a while which functions its map data allows, and runs
// no jobs of its own.
var modeDatabases = map[string]*testdb.Prepared{
	"off": testdb.NewPrepared(prepareModeDatabase), "off again": testdb.NewPrepared(prepareModeDatabase), "strict": testdb.NewPrepared(prepareModeDatabase),
}

func prepareModeDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	if err := migrate.Run(ctx, pool); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(modeDir, "maps.sql"))
	if err != nil {
		return err
	}
	if _, err = pool.Exec(ctx, string(data)); err != nil {
		return err
	}
	// The jobs of the database itself run when a background worker is free,
	// and the server lists their last runs.
	for _, sql := range []string{"SELECT _timescaledb_functions.stop_background_workers()",
		"SELECT alter_job(job_id, scheduled => false) FROM timescaledb_information.jobs", "DELETE FROM _timescaledb_internal.bgw_job_stat"} {
		if _, err = pool.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

// modeUpload returns the content type and the body of an upload:
//
//	gpx [<start> [<points>]]   a recording on a straight line, twenty
//	                           minutes unless it has fewer points than 240
//	png <field>                a small picture in the form field
func modeUpload(t *testing.T, what string) (string, []byte) {
	t.Helper()
	kind, detail, _ := strings.Cut(what, " ")
	field, name, content, data := detail, "synthetic.png", "image/png", modeImage()
	if kind == "gpx" {
		begin, count, _ := strings.Cut(cmp.Or(detail, "2026-11-03T08:00"), " ")
		start, err := time.Parse("2006-01-02T15:04", begin)
		points, wrong := strconv.Atoi(cmp.Or(count, "240"))
		if err = errors.Join(err, wrong); err != nil {
			t.Fatal(err)
		}
		field, name, content, data = "file", "synthetic-ride.gpx", "application/octet-stream", modeTrack(start, points)
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, name)}, "Content-Type": {content}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = writer.Close()
	return writer.FormDataContentType(), form.Bytes()
}

func modeTrack(start time.Time, points int) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><name>Synthetic ride</name><type>cycling</type><trkseg>`)
	for i := range points {
		fmt.Fprintf(&b, `<trkpt lat="%.6f" lon="%.6f"><ele>%d</ele><time>%s</time></trkpt>`,
			1+float64(i)*0.0002, 1+float64(i)*0.0001, 500+i%40, start.Add(time.Duration(i)*5*time.Second).Format(time.RFC3339))
	}
	b.WriteString(`</trkseg></trk></gpx>`)
	return []byte(b.String())
}
