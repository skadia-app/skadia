package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// modeServiceToken is the secret between the server and its ML service. The
// plan sends it as "service".
const modeServiceToken = "synthetic-service-token"

// modeServices stands in for the services the server asks for its answers:
// the tile server, which tells the account it was asked for, the ML service, a
// language model and those of modeOutside. It returns the environment that
// points a server to them, with a key for the secrets among its settings.
func modeServices(t *testing.T, mail *modeMail) []string {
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
		_, _ = w.Write(modeImage(16))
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
	speech := func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"state": "ready", "present": 7, "size": 7, "installed": map[string]int{"nano": 7}})
	}
	mux.HandleFunc("GET /speech/state", speech)
	mux.HandleFunc("PUT /speech/model", speech)
	mux.HandleFunc("POST /speech/recognize", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"text": "Synthetic words", "samples": 1, "speech": true})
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
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var ask struct{ Stream bool }
		if _ = json.NewDecoder(r.Body).Decode(&ask); !ask.Stream {
			answer(w, map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": "Synthetic answer"}, "finish_reason": "stop"}}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{"content":"Synthetic answer"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	})
	track := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(modeTrack(time.Date(2026, 9, 7, 8, 0, 0, 0, time.UTC), 240))
	}
	mux.HandleFunc("GET /synthetic-ride.gpx", track)
	mux.HandleFunc("GET /v007/tours/77.gpx", track)
	tour := map[string]any{"id": 77, "name": "Synthetic tour", "type": "tour_recorded", "sport": "touringbicycle", "date": "2026-09-07T08:00:00Z", "distance": 5948, "duration": 1195}
	mux.HandleFunc("GET /v007/tours/77", func(w http.ResponseWriter, _ *http.Request) { answer(w, tour) })
	mux.HandleFunc("GET /v007/users/synthetic/tours/", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"_embedded": map[string]any{"tours": []any{tour}}, "page": map[string]int{"totalPages": 1}})
	})
	mux.HandleFunc("GET /v006/account/email/{email}/", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]string{"username": "synthetic", "password": "synthetic"})
	})
	garmin := &garmintest.Server{}
	garmin.Set("synthetic", garmintest.Activity(78, 5, "cycling", "2026-09-08 10:00:00", "2026-09-08 08:00:00", 1195),
		garmintest.Activity(79, 5, "cycling", "2026-09-09 10:00:00", "2026-09-09 08:00:00", 1195))
	garmin.SetFile(79, garmintest.Archive(map[string]string{"79.gpx": string(modeTrack(time.Date(2026, 9, 9, 8, 0, 0, 0, time.UTC), 240))}))
	mux.Handle("POST /personalapitoken-service/", garmin)
	mux.Handle("GET /activitylist-service/", garmin)
	mux.Handle("GET /download-service/", garmin)
	day := modeDay.AddDate(0, 0, -3).Format(time.DateOnly)
	wake := modeDay.AddDate(0, 0, -3).Truncate(24 * time.Hour).Add(5 * time.Hour)
	garmin.SetHealth("synthetic", garmintest.Health{
		Days:   []garminapi.DailySummary{{CalendarDate: day, Movement: &garminapi.MovementV2{Steps: &garminapi.MovementValueV2{Value: new(5000.0)}}, HeartRate: &garminapi.HeartRateV2{RestingValue: new(50.0)}}},
		Nights: []garminapi.DailySleep{{CalendarDate: day, SleepStartTimestampGMT: new(wake.Add(-7 * time.Hour).UnixMilli()), SleepEndTimestampGMT: new(wake.UnixMilli())}},
		HRV:    []garminapi.HRVSummary{{CalendarDate: day, LastNightAvg: new(55.0)}},
		Weights: []garminapi.DailyWeightSummary{{SummaryDate: day,
			AllWeightMetrics: []garminapi.DateWeight{{CalendarDate: day, Weight: new(70000.0), TimestampGMT: new(float64(wake.UnixMilli()))}}}},
		FitnessAge: map[string]float64{day: 33}, Pulse: []garminapi.DailyHeartRate{garmintest.PulseOf(day, garmintest.Reading{At: wake, Value: new(55.0)})},
	})
	for _, service := range []string{"usersummary", "sleep", "hrv", "weight", "fitnessage", "wellness"} {
		mux.Handle("GET /"+service+"-service/", garmin)
	}
	mux.HandleFunc("GET /brouter", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, json.RawMessage(`{"type":"FeatureCollection","features":[{"type":"Feature","properties":{"track-length":"1200","messages":[]},"geometry":{"type":"LineString","coordinates":[[1,1,500],[1.005,1.01,520]]}}]}`))
	})
	// Two services share this path; each finds its own field.
	mux.HandleFunc("GET /reverse", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, json.RawMessage(`{"features":[{"properties":{"city":"Synthetic city","countrycode":"XX"}}],
            "address":{"town":"Synthetic town","country":"Synthetic country","country_code":"xa"}}`))
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"data": []map[string]string{{"id": "synthetic-model"}}})
	})
	archive := modeMapArchive(t)
	mux.HandleFunc("GET /build/{name}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(archive))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	// An archive in several parts has a manifest. The takeover of the workshop
	// is a setting that the plan changes.
	return []string{"SMTP_PORT=" + mail.listen(t), "BROUTER_URL=" + server.URL, "HOTFOLDER_MODE=self-service", "WORKSHOP_AUTO_TAKEOVER=", "MAP_PROXY_ALLOWED_ENDPOINTS=" + modeMapServer, "LLM_ALLOWED_ENDPOINTS=" + modeModelServer, "GOOGLE_CLIENT_ID=synthetic-client", "GOOGLE_CLIENT_SECRET=synthetic-secret", "GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES=1", "ENCRYPTION_KEY=" + strings.Repeat("ab", 32), "MARTIN_URL=" + server.URL, "OFFLINE_MAP_UPSTREAM_URL=" + server.URL + "/build", "ML_SERVICE_URL=" + server.URL, "ML_CALLBACK_SECRET=" + modeServiceToken}
}

// modeMail receives the mail of one server and keeps the token of the last
// link that went to each address. The server sends no mail before a plan sets
// smtp.host.
type modeMail struct {
	mu     sync.Mutex
	tokens map[string]string
}

var modeMailToken = regexp.MustCompile(`[?&]token=([\w-]+)`)

func (m *modeMail) listen(t *testing.T) (port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go m.receive(textproto.NewConn(conn))
		}
	}()
	return strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
}

func (m *modeMail) receive(conn *textproto.Conn) {
	defer conn.Close()
	to, reply := "", "220 synthetic"
	for {
		_ = conn.PrintfLine("%s", reply)
		line, err := conn.ReadLine()
		if err != nil {
			return
		}
		reply = "250 synthetic"
		switch verb, rest, _ := strings.Cut(line, ":"); strings.ToUpper(verb) {
		case "RCPT TO":
			to = strings.Trim(rest, "<> ")
		case "QUIT":
			reply = "221 synthetic"
		case "DATA":
			_ = conn.PrintfLine("354 synthetic")
			raw, _ := io.ReadAll(conn.DotReader())
			// The text is quoted-printable.
			text := strings.NewReplacer("=\n", "", "=3D", "=").Replace(string(raw))
			if found := modeMailToken.FindStringSubmatch(text); found != nil {
				m.mu.Lock()
				m.tokens[to] = found[1]
				m.mu.Unlock()
			}
		}
	}
}

func (m *modeMail) token(to string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokens[to]
}

// modeMapServer is a map server in the network of the installation, as an
// administrator allows it.
const modeMapServer = "10.20.30.40:80"

// modeModelServer is where an administrator runs a language model.
const modeModelServer = "10.20.30.41:80"

// modeOutside are the services outside the installation that modeServices
// stands in for.
var modeOutside = []string{"api.komoot.de", "api.pwnedpasswords.com", "archive-api.open-meteo.com", "historical-forecast-api.open-meteo.com",
	"nominatim.openstreetmap.org", "oauth2.googleapis.com", "personal.connectapi.garmin.com", "photon.komoot.io", "www.googleapis.com", "www.komoot.com"}

// replaceModeServices runs in the program of the server. It leads what goes
// to a map server or to a service of modeOutside to modeServices, and
// shortens the time that uploads have to settle. Whatever else leaves this
// machine is refused and fails the run, because the answer of a real service
// differs between two servers. What does not use the default transport is
// noticed when it resolves a name.
func replaceModeServices() {
	uploadDebounce, mailInterval = 100*time.Millisecond, 200*time.Millisecond
	handler.LeaseJobTick = 5 * time.Second
	services, _ := url.Parse(os.Getenv("MARTIN_URL"))
	outbound.DefaultDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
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
// and the routing tile of the ways in maps.sql on flat land. The archive is
// one that an older version left for media.sql, and the map file one that an
// import left.
func writeModeFiles(t *testing.T, root string, db *pgxpool.Pool) {
	t.Helper()
	core := orb.Bound{Min: orb.Point{1, 1}, Max: orb.Point{2, 2}}
	forest := coverage.NewGrid(core, 1000)
	for i := range forest.Data {
		forest.Data[i] = 80
	}
	if err := coverage.WriteTileGrids(&coverage.TileGrids{Layers: map[string]*coverage.CoverageGrid{coverage.LayerForest: forest}}, nil, filepath.Join(root, "routing", "coverage"), core, coverage.LayerForest); err != nil {
		t.Fatal(err)
	}
	heights := filepath.Join(root, "dem_data_dir", dem.SourceGLO30)
	if err := os.Mkdir(heights, 0o700); err != nil {
		t.Fatal(err)
	}
	cell := filepath.Join(heights, "N01E001.hgt")
	if err := os.WriteFile(cell, make([]byte, 1201*1201*2), 0o600); err != nil {
		t.Fatal(err)
	}
	// The inventory records the time of the file, which is the same for each server.
	built := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(cell, built, built); err != nil {
		t.Fatal(err)
	}
	tiles := filepath.Join(root, "routing", "tiles")
	for _, dir := range []string{tiles, filepath.Join(root, "hotfolder")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := graph.BuildTile(t.Context(), db, graph.TileIDFromCoord(1, 1), tiles, []string{heights}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"tmpdir/skadia-export-synthetic.zip", "osm_data_dir/synthetic-filtered.osm.pbf"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// modeImage is a square picture of one colour.
func modeImage(side int) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, side, side)))
	return b.Bytes()
}

// modeMapArchive is a map of the world in which every tile is the same.
func modeMapArchive(t *testing.T) []byte {
	t.Helper()
	var tile bytes.Buffer
	packed := gzip.NewWriter(&tile)
	_, _ = packed.Write([]byte("synthetic tile"))
	_ = packed.Close()
	const tiles = (1<<32 - 1) / 3 // of the zoom levels 0 to 15
	root, wrong := pmtiles.SerializeEntries([]pmtiles.EntryV3{{Length: uint32(tile.Len()), RunLength: tiles}}, pmtiles.Gzip)
	meta, err := pmtiles.SerializeMetadata(map[string]any{"name": "synthetic", "version": "4.0.0", "vector_layers": []any{}}, pmtiles.Gzip)
	if err = errors.Join(err, wrong); err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{SpecVersion: 3, Clustered: true, InternalCompression: pmtiles.Gzip, TileCompression: pmtiles.Gzip, TileType: pmtiles.Mvt,
		MaxZoom: 15, AddressedTilesCount: tiles, TileEntriesCount: 1, TileContentsCount: 1,
		RootOffset: pmtiles.HeaderV3LenBytes, RootLength: uint64(len(root)), MetadataLength: uint64(len(meta)), TileDataLength: uint64(tile.Len())}
	h.MetadataOffset = h.RootOffset + h.RootLength
	h.LeafDirectoryOffset = h.MetadataOffset + h.MetadataLength
	h.TileDataOffset = h.LeafDirectoryOffset
	return slices.Concat(pmtiles.SerializeHeader(h), root, meta, tile.Bytes())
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
//	png <field> [<side>]       a picture in the form field, small unless it
//	                           has more pixels a side than 16
//	pdf <field>                an empty document in the form field
//	profile                    a routing profile
//	brf                        a routing profile of another kind
//	export                     the export whose manifest and rows earlier steps
//	                           kept, as one file of an earlier version
//	zip                        what another service hands out of an account
//	zip copy                   a copy of an account with one bicycle
func modeUpload(t *testing.T, what string, saved map[string][]byte) (string, []byte) {
	t.Helper()
	kind, detail, _ := strings.Cut(what, " ")
	field, name, content, data := detail, "synthetic.png", "image/png", []byte(nil)
	switch kind {
	case "png":
		var side string
		field, side, _ = strings.Cut(detail, " ")
		pixels, err := strconv.Atoi(cmp.Or(side, "16"))
		if err != nil {
			t.Fatal(err)
		}
		data = modeImage(pixels)
	case "pdf":
		name, content, data = "synthetic.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n")
	case "profile":
		field, name, content = "files", "synthetic.json", "application/json"
		data = []byte(`{"name":"Synthetic import","profile":"trekking","sport_types":["cycling"],"uphill_cost":1,"downhill_cost":60,"allow_ferries":true,"uphill_cutoff_pct":1.5,"downhill_cutoff_pct":1.5,"elev_penalty_buffer_m":5,"elev_max_buffer_m":10,"elev_buffer_reduce":0,"allow_steps":true,"turn_cost":90,"pass0_coefficient":3}`)
	case "export":
		field, name, content, data = "file", "synthetic.zip", "application/zip", modeOlderExport(t, saved["manifest"], saved["rows"])
	case "brf":
		field, name, content, data = "file", "synthetic.brf", "application/octet-stream", []byte("---context:global\n")
	case "zip":
		field, name, content, data = "file", "synthetic.zip", "application/zip", modeArchive(detail)
	case "gpx":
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

// modeArchive is what other services hand out: a profile and a list with one
// recording. A copy is what this service hands out.
func modeArchive(kind string) []byte {
	var b bytes.Buffer
	archive := zip.NewWriter(&b)
	files := map[string][]byte{
		"DI_CONNECT/DI-Connect-User/user_profile.json": []byte(`{"gender":"FEMALE","birthDate":"1990-02-03"}`),
		"activities.csv": []byte("Activity ID,Activity Date,Activity Name,Activity Type,Filename,Elapsed Time\n701,\"Sep 14, 2026, 8:00:00 AM\",Synthetic ride,Ride,701.gpx,1195\n"),
		"701.gpx":        modeTrack(time.Date(2026, 9, 14, 8, 0, 0, 0, time.UTC), 240),
	}
	if kind == "copy" {
		files = map[string][]byte{
			"manifest.json":  []byte(`{"format_version":1,"schema_migration":444,"user_id":"00000000-0000-4000-8000-000000000001"}`),
			"data/gear.json": []byte(`[{"id":"00000000-0000-4000-8000-000000000002","user_id":"00000000-0000-4000-8000-000000000001","name":"Synthetic archived","type":"bike","scope":"bike"}]`),
		}
	}
	for name, data := range files {
		file, _ := archive.Create(name)
		_, _ = file.Write(data)
	}
	_ = archive.Close()
	return b.Bytes()
}

// modeOlderExport is the export of an account as one file, as an earlier
// version of the program wrote it.
func modeOlderExport(t *testing.T, manifest, rows []byte) []byte {
	t.Helper()
	var about map[string]any
	parts, err := zip.NewReader(bytes.NewReader(rows), int64(len(rows)))
	err = errors.Join(err, json.Unmarshal(manifest, &about))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	archive := zip.NewWriter(&b)
	delete(about, "multipart")
	delete(about, "parts")
	about["schema_migration"] = 500
	file, _ := archive.Create("manifest.json")
	_ = json.NewEncoder(file).Encode(about)
	for _, file := range parts.File {
		if err := archive.Copy(file); err != nil {
			t.Fatal(err)
		}
	}
	_ = archive.Close()
	return b.Bytes()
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
