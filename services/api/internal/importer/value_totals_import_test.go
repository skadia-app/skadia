package importer

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Synthetic hike for the import tests: 1 Hz, walking north with an
// east-west wiggle, one stop, a smooth climb and descent. Positions are
// offsets in metres from an arbitrary synthetic origin.

const (
	ivLat0 = -51.7
	ivLng0 = -141.3
)

var ivStart = time.Date(2033, 3, 4, 8, 0, 0, 0, time.UTC)

const ivDurationS = 3600

func ivPoints(start time.Time) []model.StreamPoint {
	const speed, climb, stopFrom, stopS = 1.3, 300.0, 1500, 300
	out := make([]model.StreamPoint, 0, ivDurationS+1)
	north, total := 0.0, 0.0
	var prevE, prevN float64
	for s := 0; s <= ivDurationS; s++ {
		moving := s < stopFrom || s >= stopFrom+stopS
		if s > 0 && moving {
			north += speed
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		je := 0.3 * math.Sin(float64(s)*1.7)
		jn := 0.3 * math.Cos(float64(s)*1.3)
		lat := ivLat0 + (north+jn)/geo.MetersPerDegreeLat
		lng := ivLng0 + (east+je)/(geo.MetersPerDegreeLat*math.Cos(ivLat0*math.Pi/180))
		alt := 800 + climb/2*(1-math.Cos(2*math.Pi*float64(s)/float64(ivDurationS)))
		v := 0.0
		if moving {
			v = speed
		}
		out = append(out, model.StreamPoint{
			Time:         start.Add(time.Duration(s) * time.Second),
			Lat:          new(lat),
			Lng:          new(lng),
			AltitudeM:    new(alt),
			SpeedMS:      new(v),
			DistanceM:    new(total),
			GpsAccuracyM: new(int16(4)),
		})
	}
	return out
}

// ivRef holds the candidate values of the synthetic hike, computed with the
// check library directly.
type ivRef struct{ GPS, Gain, Loss, Moving float64 }

func ivReference(t *testing.T, start time.Time) ivRef {
	t.Helper()
	pts := ivPoints(start)
	el := float64(ivDurationS)
	r := valuecheck.Check(valuecheck.CheckInput{
		Input:    valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time},
		ElapsedS: &el,
	})
	cand := func(mr valuecheck.MetricResult, src valuecheck.Source) valuecheck.Candidate {
		for _, c := range mr.Candidates {
			if c.Source == src {
				return c
			}
		}
		t.Fatalf("no %s candidate for %s", src, mr.Metric)
		return valuecheck.Candidate{}
	}
	gps := cand(r.Distance, valuecheck.SourceGPS)
	elev := cand(r.Elevation, valuecheck.SourceRecording)
	mt := cand(r.MovingTime, valuecheck.SourceRecording)
	return ivRef{GPS: gps.Value, Gain: elev.Value, Loss: *elev.LossValue, Moving: mt.Value}
}

type ivEnv struct {
	t    *testing.T
	ctx  context.Context
	db   *database.DB
	svc  *Service
	user string
}

type ivNoWeather struct{}

func (ivNoWeather) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

type ivNoGeocoder struct{}

func (ivNoGeocoder) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return nil, nil
}

func newIVEnv(t *testing.T) *ivEnv {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	var user string
	name := "value-import-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	svc := &Service{DB: db, Stage1Deps: &enrichment.Stage1Deps{Weather: ivNoWeather{}, Geocoder: ivNoGeocoder{}}}
	return &ivEnv{t: t, ctx: ctx, db: db, svc: svc, user: user}
}

func (e *ivEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *ivEnv) setSwitch(on bool) {
	e.t.Helper()
	e.exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = EXCLUDED.enable_value_auto_correction`,
		e.user, on)
}

// hikeData is the parsed form of the synthetic hike with the given file
// distance; the other totals match the recording.
func (e *ivEnv) hikeData(start time.Time, ref ivRef, distM float64, hash string) *model.ActivityData {
	return &model.ActivityData{
		FileHash:       hash,
		FileFormat:     "fit",
		SportType:      "hiking",
		StartedAt:      start,
		EndedAt:        start.Add(ivDurationS * time.Second),
		ElapsedTimeS:   ivDurationS,
		MovingTimeS:    int(math.Round(ref.Moving)),
		DistanceM:      distM,
		ElevationGainM: ref.Gain,
		ElevationLossM: ref.Loss,
		AvgSpeedMS:     distM / ref.Moving,
		MaxSpeedMS:     2.2,
		HasGPS:         true,
		Streams:        ivPoints(start),
		TotalsOrigins: model.TotalsOrigins{
			Distance: model.OriginDeviceSession, Elevation: model.OriginDeviceSession, MovingTime: model.OriginDeviceSession,
		},
	}
}

// importNew runs the import entry point and PostProcess like the upload
// handler does and returns the activity id.
func (e *ivEnv) importNew(data *model.ActivityData, strategy ConflictStrategy) (string, string) {
	e.t.Helper()
	res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "webui", ConflictStrategy: strategy})
	if err != nil {
		e.t.Fatalf("ProcessActivity: %v", err)
	}
	if res.Status == "created" || res.ShouldPostProcess() {
		if err := e.svc.PostProcess(e.ctx, e.user, res.ActivityID, data, "", "fit", "hike.fit"); err != nil {
			e.t.Fatalf("PostProcess: %v", err)
		}
	}
	return res.ActivityID, res.Status
}

type ivRow struct {
	Source, Origin, Verdict, Review, FileOrigin *string
	FileValue, FileLoss, Applied                *float64
	Version                                     int
}

func (e *ivEnv) row(id string, m valuecheck.Metric) (ivRow, bool) {
	e.t.Helper()
	var r ivRow
	err := e.db.Pool.QueryRow(e.ctx, `
		SELECT source, origin, verdict, review_state, file_origin, file_value, file_loss_value, applied_value, version
		FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`, id, string(m)).Scan(
		&r.Source, &r.Origin, &r.Verdict, &r.Review, &r.FileOrigin, &r.FileValue, &r.FileLoss, &r.Applied, &r.Version)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r, false
		}
		e.t.Fatalf("load row: %v", err)
	}
	return r, true
}

type ivCols struct {
	DistanceM, GainM, LossM *float64
	MovingS                 *int
	DistanceSource          *string
}

func (e *ivEnv) cols(id string) ivCols {
	e.t.Helper()
	var c ivCols
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT distance_m, elevation_gain_m, elevation_loss_m, moving_time_s, distance_source
		FROM activities WHERE id = $1`, id).Scan(&c.DistanceM, &c.GainM, &c.LossM, &c.MovingS, &c.DistanceSource); err != nil {
		e.t.Fatalf("load activity: %v", err)
	}
	return c
}

func ivStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ivNear(p *float64, want, tol float64) bool { return p != nil && math.Abs(*p-want) <= tol }

func TestImportValueDecisions_NewImport(t *testing.T) {
	t.Run("switch on applies auto gps distance", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		fileDist := ref.GPS * 0.5 // device under-count: impossible
		id, status := e.importNew(e.hikeData(ivStart, ref, fileDist, "iv-"+uuid.NewString()), "")
		if status != "created" {
			t.Fatalf("status = %s, want created", status)
		}
		r, ok := e.row(id, valuecheck.MetricDistance)
		if !ok {
			t.Fatal("no distance decision row after import")
		}
		if ivStr(r.Source) != "gps" || ivStr(r.Origin) != "auto" || ivStr(r.Verdict) != "impossible" || ivStr(r.Review) != "open" {
			t.Fatalf("distance row = %s/%s verdict %s review %s, want gps/auto impossible open",
				ivStr(r.Source), ivStr(r.Origin), ivStr(r.Verdict), ivStr(r.Review))
		}
		if !ivNear(r.FileValue, fileDist, 1e-6) || ivStr(r.FileOrigin) != "device_session" {
			t.Fatalf("file value = %v (%s), want %v device_session", r.FileValue, ivStr(r.FileOrigin), fileDist)
		}
		c := e.cols(id)
		if !ivNear(c.DistanceM, ref.GPS, 1e-6) || !ivNear(r.Applied, ref.GPS, 1e-6) {
			t.Fatalf("distance_m = %v applied = %v, want GPS %v", c.DistanceM, r.Applied, ref.GPS)
		}
		if ivStr(c.DistanceSource) != "computed" {
			t.Fatalf("distance_source = %s, want computed", ivStr(c.DistanceSource))
		}
		// The plausible metrics carry their file values without a decision.
		er, ok := e.row(id, valuecheck.MetricElevation)
		if !ok || er.Source != nil || ivStr(er.Verdict) != "plausible" || !ivNear(er.FileValue, ref.Gain, 1e-6) {
			t.Fatalf("elevation row = %+v (exists %v), want plausible file value without decision", er, ok)
		}
	})

	t.Run("switch off leaves a hint", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(false)
		ref := ivReference(t, ivStart)
		fileDist := ref.GPS * 0.5
		id, _ := e.importNew(e.hikeData(ivStart, ref, fileDist, "iv-"+uuid.NewString()), "")
		r, ok := e.row(id, valuecheck.MetricDistance)
		if !ok || r.Source != nil || ivStr(r.Verdict) != "impossible" || ivStr(r.Review) != "open" {
			t.Fatalf("distance row = %+v (exists %v), want an open impossible hint without decision", r, ok)
		}
		if c := e.cols(id); !ivNear(c.DistanceM, fileDist, 1e-6) || ivStr(c.DistanceSource) != "device" {
			t.Fatalf("distance_m = %v source %s, want file value %v device", c.DistanceM, ivStr(c.DistanceSource), fileDist)
		}
	})

	t.Run("without gps the check still runs", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		start := ivStart.Add(48 * time.Hour)
		data := &model.ActivityData{
			FileHash: "iv-" + uuid.NewString(), FileFormat: "fit", SportType: "training",
			StartedAt: start, EndedAt: start.Add(1800 * time.Second), ElapsedTimeS: 1800,
			MovingTimeS: 1700, IsIndoor: true,
		}
		id, _ := e.importNew(data, "")
		r, ok := e.row(id, valuecheck.MetricMovingTime)
		if !ok || r.Source != nil || !ivNear(r.FileValue, 1700, 1e-9) || ivStr(r.FileOrigin) != "device_session" {
			t.Fatalf("moving time row = %+v (exists %v), want file value 1700 device_session without decision", r, ok)
		}
		if c := e.cols(id); c.MovingS == nil || *c.MovingS != 1700 || c.DistanceM != nil {
			t.Fatalf("columns = %+v, want moving 1700 and no distance", c)
		}
	})
}

func TestImportValueDecisions_ReImport(t *testing.T) {
	t.Run("same file keeps user and auto decisions", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		fileDist := ref.GPS * 0.5
		hash := "iv-" + uuid.NewString()
		id, _ := e.importNew(e.hikeData(ivStart, ref, fileDist, hash), "")
		if r, _ := e.row(id, valuecheck.MetricDistance); ivStr(r.Origin) != "auto" {
			t.Fatalf("precondition: distance origin = %s, want auto", ivStr(r.Origin))
		}
		// The user keeps the file moving time explicitly.
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{UserDecision: &database.UserDecision{
			Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceFile,
		}}); err != nil {
			t.Fatalf("user decision: %v", err)
		}

		id2, status := e.importNew(e.hikeData(ivStart, ref, fileDist, hash), StrategyReplaceAll)
		if id2 != id || status != "replaced" {
			t.Fatalf("re-import = %s/%s, want replaced %s", id2, status, id)
		}
		mt, _ := e.row(id, valuecheck.MetricMovingTime)
		if ivStr(mt.Source) != "file" || ivStr(mt.Origin) != "user" {
			t.Fatalf("moving time decision = %s/%s, want file/user", ivStr(mt.Source), ivStr(mt.Origin))
		}
		d, _ := e.row(id, valuecheck.MetricDistance)
		if ivStr(d.Source) != "gps" || ivStr(d.Origin) != "auto" || d.Version != 1 {
			t.Fatalf("distance decision = %s/%s v%d, want the same gps/auto v1", ivStr(d.Source), ivStr(d.Origin), d.Version)
		}
		if c := e.cols(id); !ivNear(c.DistanceM, ref.GPS, 1e-6) {
			t.Fatalf("distance_m = %v, want GPS %v", c.DistanceM, ref.GPS)
		}
	})

	t.Run("different file drops auto and keeps user", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		fileDist := ref.GPS * 0.5
		id, _ := e.importNew(e.hikeData(ivStart, ref, fileDist, "iv-"+uuid.NewString()), "")
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{UserDecision: &database.UserDecision{
			Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceFile,
		}}); err != nil {
			t.Fatalf("user decision: %v", err)
		}
		// With the switch off a kept auto decision would stay; a
		// replaced file must not keep it.
		e.setSwitch(false)
		newDist := ref.GPS * 0.55
		other := e.hikeData(ivStart, ref, newDist, "iv-"+uuid.NewString())
		if err := ReplaceActivity(e.ctx, e.db, id, other); err != nil {
			t.Fatalf("ReplaceActivity: %v", err)
		}
		d, _ := e.row(id, valuecheck.MetricDistance)
		if d.Source != nil || !ivNear(d.FileValue, newDist, 1e-6) {
			t.Fatalf("after replace: distance decision %s/%s file %v, want none and file %v",
				ivStr(d.Source), ivStr(d.Origin), d.FileValue, newDist)
		}
		if c := e.cols(id); !ivNear(c.DistanceM, newDist, 1e-6) {
			t.Fatalf("after replace: distance_m = %v, want the new file value %v", c.DistanceM, newDist)
		}
		if err := e.svc.PostProcess(e.ctx, e.user, id, other, "", "fit", "other.fit"); err != nil {
			t.Fatalf("PostProcess: %v", err)
		}
		d, _ = e.row(id, valuecheck.MetricDistance)
		if d.Source != nil || ivStr(d.Verdict) != "impossible" || ivStr(d.Review) != "open" {
			t.Fatalf("after re-evaluation: distance %s/%s verdict %s, want an open hint without decision",
				ivStr(d.Source), ivStr(d.Origin), ivStr(d.Verdict))
		}
		mt, _ := e.row(id, valuecheck.MetricMovingTime)
		if ivStr(mt.Source) != "file" || ivStr(mt.Origin) != "user" {
			t.Fatalf("moving time decision = %s/%s, want file/user kept", ivStr(mt.Source), ivStr(mt.Origin))
		}
	})
}

func (e *ivEnv) fileHash(id string) string {
	e.t.Helper()
	var h *string
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT file_hash FROM activities WHERE id = $1`, id).Scan(&h); err != nil {
		e.t.Fatalf("load file hash: %v", err)
	}
	return ivStr(h)
}

func TestImportValueDecisions_ReplacedFileIdentity(t *testing.T) {
	t.Run("re-import of the replacing file keeps auto and review", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS*0.5, "iv-a-"+uuid.NewString()), "")

		hashB := "iv-b-" + uuid.NewString()
		fileB := e.hikeData(ivStart, ref, ref.GPS*0.55, hashB)
		fileB.FileFormat, fileB.OriginalName = "fit", "replacement.fit"
		if err := ReplaceActivity(e.ctx, e.db, id, fileB); err != nil {
			t.Fatalf("ReplaceActivity: %v", err)
		}
		if got := e.fileHash(id); got != hashB {
			t.Fatalf("file_hash after replace = %q, want the replacing file's %q", got, hashB)
		}
		if err := e.svc.PostProcess(e.ctx, e.user, id, fileB, "", "fit", "replacement.fit"); err != nil {
			t.Fatalf("PostProcess: %v", err)
		}
		d, _ := e.row(id, valuecheck.MetricDistance)
		if ivStr(d.Source) != "gps" || ivStr(d.Origin) != "auto" {
			t.Fatalf("after replace: distance %s/%s, want gps/auto", ivStr(d.Source), ivStr(d.Origin))
		}
		e.exec(`UPDATE activity_value_decisions SET review_state = 'acknowledged', acknowledged_at = now()
		        WHERE activity_id = $1 AND metric = 'distance'`, id)
		before := d.Version

		id2, status := e.importNew(e.hikeData(ivStart, ref, ref.GPS*0.55, hashB), StrategyReplaceAll)
		if id2 != id || status != "replaced" {
			t.Fatalf("re-import of B = %s/%s, want replaced %s", id2, status, id)
		}
		d, _ = e.row(id, valuecheck.MetricDistance)
		if ivStr(d.Source) != "gps" || ivStr(d.Origin) != "auto" || ivStr(d.Review) != "acknowledged" || d.Version != before {
			t.Fatalf("after re-import of B: distance %s/%s review %s v%d, want gps/auto acknowledged v%d",
				ivStr(d.Source), ivStr(d.Origin), ivStr(d.Review), d.Version, before)
		}
	})

	t.Run("a hash held by another activity is kept", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		hashA := "iv-a-" + uuid.NewString()
		id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, hashA), "")
		taken := "iv-taken-" + uuid.NewString()
		other := ivStart.Add(240 * time.Hour)
		e.exec(`INSERT INTO activities (user_id, sport_type, started_at, file_hash) VALUES ($1, 'hiking', $2, $3)`,
			e.user, other, taken)
		if err := ReplaceActivity(e.ctx, e.db, id, e.hikeData(ivStart, ref, ref.GPS, taken)); err != nil {
			t.Fatalf("ReplaceActivity: %v", err)
		}
		if got := e.fileHash(id); got != hashA {
			t.Fatalf("file_hash = %q, want the stored %q kept", got, hashA)
		}
	})

	t.Run("a stored original keeps its format and name; origins follow the new file", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		first := e.hikeData(ivStart, ref, ref.GPS, "iv-a-"+uuid.NewString())
		first.FileFormat, first.OriginalName = "gpx", "stored.gpx"
		first.TotalsOrigins = model.TotalsOrigins{}
		id, _ := e.importNew(first, "")
		var fileID string
		if err := e.db.Pool.QueryRow(e.ctx, `
			INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes, parent_type, parent_id)
			VALUES ($1, 'activity', 'local', 'synthetic/stored.gpx', 'application/gpx+xml', 'stored.gpx', 1, 'activity', $2)
			RETURNING id::text`, e.user, id).Scan(&fileID); err != nil {
			t.Fatalf("insert stored original: %v", err)
		}
		e.exec(`UPDATE activities SET file_id = $2, original_file_format = 'gpx', original_filename = 'stored.gpx' WHERE id = $1`, id, fileID)

		hashB := "iv-b-" + uuid.NewString()
		fileB := e.hikeData(ivStart, ref, ref.GPS, hashB)
		fileB.FileFormat, fileB.OriginalName = "fit", "replacement.fit"
		fileB.TotalsOrigins = model.TotalsOrigins{}
		if err := ReplaceActivity(e.ctx, e.db, id, fileB); err != nil {
			t.Fatalf("ReplaceActivity: %v", err)
		}
		var format, name string
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT original_file_format, original_filename FROM activities WHERE id = $1`, id).Scan(&format, &name); err != nil {
			t.Fatalf("load file info: %v", err)
		}
		if format != "gpx" || name != "stored.gpx" {
			t.Fatalf("file info = %s/%s, want the stored original's gpx/stored.gpx", format, name)
		}
		if got := e.fileHash(id); got != hashB {
			t.Fatalf("file_hash = %q, want the replacing file's %q", got, hashB)
		}
		d, _ := e.row(id, valuecheck.MetricDistance)
		if got := ivStr(d.FileOrigin); got != string(model.OriginDeviceSession) {
			t.Fatalf("distance file origin = %q, want %q from the replacing fit file", got, model.OriginDeviceSession)
		}
	})
}

func TestImportValueDecisions_Enrich(t *testing.T) {
	t.Run("fills only missing file values", func(t *testing.T) {
		e := newIVEnv(t)
		e.setSwitch(true)
		ref := ivReference(t, ivStart)
		first := e.hikeData(ivStart, ref, ref.GPS, "iv-"+uuid.NewString())
		first.ElevationGainM, first.ElevationLossM = 0, 0
		first.TotalsOrigins.Elevation = ""
		id, _ := e.importNew(first, "")
		if r, _ := e.row(id, valuecheck.MetricElevation); r.FileValue != nil {
			t.Fatalf("precondition: elevation file value = %v, want absent", *r.FileValue)
		}

		dup := e.hikeData(ivStart, ref, ref.GPS*0.5, "iv-"+uuid.NewString())
		dup.TotalsOrigins = model.TotalsOrigins{Distance: model.OriginPlatform, Elevation: model.OriginPlatform, MovingTime: model.OriginPlatform}
		existing, err := e.db.GetActivity(e.ctx, id)
		if err != nil || existing == nil {
			t.Fatalf("get activity: %v", err)
		}
		if _, err := EnrichActivity(e.ctx, e.db, id, existing, dup); err != nil {
			t.Fatalf("EnrichActivity: %v", err)
		}
		d, _ := e.row(id, valuecheck.MetricDistance)
		if !ivNear(d.FileValue, ref.GPS, 1e-6) || ivStr(d.FileOrigin) != "device_session" || d.Source != nil {
			t.Fatalf("distance file = %v (%s) decision %s, want the stored %v device_session, no decision",
				d.FileValue, ivStr(d.FileOrigin), ivStr(d.Source), ref.GPS)
		}
		el, _ := e.row(id, valuecheck.MetricElevation)
		if !ivNear(el.FileValue, ref.Gain, 1e-6) || !ivNear(el.FileLoss, ref.Loss, 1e-6) || ivStr(el.FileOrigin) != "platform" {
			t.Fatalf("elevation file = %v/%v (%s), want filled %v/%v platform", el.FileValue, el.FileLoss, ivStr(el.FileOrigin), ref.Gain, ref.Loss)
		}
		if ivStr(el.Verdict) != "plausible" {
			t.Fatalf("elevation verdict = %s, want plausible (re-evaluated)", ivStr(el.Verdict))
		}
		if c := e.cols(id); !ivNear(c.GainM, ref.Gain, 1e-6) || !ivNear(c.DistanceM, ref.GPS, 1e-6) {
			t.Fatalf("columns = gain %v distance %v, want %v / %v", c.GainM, c.DistanceM, ref.Gain, ref.GPS)
		}
	})

	t.Run("a stored zero counts as missing", func(t *testing.T) {
		e := newIVEnv(t)
		start := ivStart.Add(96 * time.Hour)
		var id string
		if err := e.db.Pool.QueryRow(e.ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, distance_m, moving_time_s, original_file_format)
			VALUES ($1, 'running', $2, $3, 1800, 0, 0, 'gpx') RETURNING id`,
			e.user, start, start.Add(1800*time.Second)).Scan(&id); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		newData := &model.ActivityData{SportType: "running", DistanceM: 5000, MovingTimeS: 1750}
		n, err := EnrichActivity(e.ctx, e.db, id, &model.Activity{}, newData)
		if err != nil {
			t.Fatalf("EnrichActivity: %v", err)
		}
		if n == 0 {
			t.Error("enriched count = 0, want the filled totals counted")
		}
		c := e.cols(id)
		if !ivNear(c.DistanceM, 5000, 1e-9) || c.MovingS == nil || *c.MovingS != 1750 {
			t.Fatalf("columns = distance %v moving %v, want 5000 / 1750", c.DistanceM, c.MovingS)
		}
		if d, _ := e.row(id, valuecheck.MetricDistance); ivStr(d.FileOrigin) != "parser_derived" {
			t.Fatalf("distance file origin = %s, want parser_derived (gpx default)", ivStr(d.FileOrigin))
		}
	})
}
