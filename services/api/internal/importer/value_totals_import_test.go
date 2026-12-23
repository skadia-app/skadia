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
	"github.com/skadia-app/skadia/services/api/internal/pmc"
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
		Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time,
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
		if err := e.svc.PostProcess(e.ctx, e.user, res.ActivityID, data, "", "fit", "hike.fit", res.Origin()); err != nil {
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

type ivWeatherProbe struct {
	calls int
	fail  bool
}

func (p *ivWeatherProbe) FetchReadings(ctx context.Context, reqs []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	p.calls++
	if p.fail {
		return nil, context.DeadlineExceeded
	}
	return []model.WeatherReading{{ReadingType: reqs[0].ReadingType, RecordedAt: reqs[0].At, Tags: []string{"regen"}}}, nil
}

func TestImportSourceReplacement(t *testing.T) {
	e := newIVEnv(t)
	probe := new(ivWeatherProbe)
	e.svc.Stage1Deps.Weather = probe
	// Disambiguated labels must still match the incoming weather codes.
	e.exec(`INSERT INTO tags(user_id, name, category, is_system, system_code)
	       VALUES ($1,'Regen (System)','weather',true,'weather_rain'),
	               ($1,'Schnee (System)','weather',true,'weather_snow')`, e.user)
	ref := ivReference(t, ivStart)
	data := e.hikeData(ivStart, ref, ref.GPS, "import-rule-sources")
	data.StartLat, data.StartLng = ivLat0, ivLng0
	data.TSS = 37
	id, _ := e.importNew(data, StrategySkip)
	if probe.calls != 1 {
		t.Fatalf("weather calls = %d, want 1", probe.calls)
	}
	e.exec(`INSERT INTO activity_tags(activity_id,tag_id,assigned_by) SELECT $1,id,'manual' FROM tags WHERE user_id=$2 AND system_code='weather_snow'`, id, e.user)
	check := func(blocked, hasWeather, hasLight, hasDeviceTSS bool) {
		t.Helper()
		var unavailable, readings, light, device, rainTag, snowTag bool
		err := e.db.Pool.QueryRow(e.ctx, `SELECT 'weather'=ANY(rule_unavailable_sources),
			EXISTS (SELECT 1 FROM activity_weather WHERE activity_id=a.id),time_of_day IS NOT NULL,tss IS NOT NULL,
			'Regen (System)'=ANY(tags), 'Schnee (System)'=ANY(tags)
			FROM activities a WHERE a.id=$1`, id).Scan(&unavailable, &readings, &light, &device, &rainTag, &snowTag)
		if err != nil || unavailable != blocked || readings != hasWeather || light != hasLight || device != hasDeviceTSS || rainTag != hasWeather || (!hasWeather && !snowTag) {
			t.Fatalf("blocked=%v readings=%v light=%v device=%v tags=%v,%v err=%v", unavailable, readings, light, device, rainTag, snowTag, err)
		}
	}
	check(false, true, true, true)
	probe.fail = true
	data.TSS = 0
	e.importNew(data, StrategyReplaceAll)
	check(true, true, true, false)
	data.IsVirtual = true
	e.importNew(data, StrategyReplaceAll)
	check(false, false, false, false)
	if probe.calls != 2 {
		t.Fatalf("weather calls = %d, want 2", probe.calls)
	}
}

func TestImportPhasesAwaitMatchingAndSuppressReplacementDelivery(t *testing.T) {
	e := newIVEnv(t)
	e.exec(`INSERT INTO automation_rules (user_id,name,trigger_event,is_active,conditions,actions)
 VALUES ($1,'First phase','on_import',true,'[{"field":"sport_type","op":"eq","value":"cycling"}]',
 '[{"action":"set_intensity","params":{"intensity":"locker"}},{"action":"notify","params":{"template":"first"}}]'),
 ($1,'Second phase','on_enrichment_complete',true,'[{"field":"sport_type","op":"eq","value":"cycling"}]',
 '[{"action":"set_intensity","params":{"intensity":"moderat"}},{"action":"notify","params":{"template":"second"}}]')`, e.user)
	calls := 0
	e.svc.SegmentMatcher = func(ctx context.Context, a *model.Activity) (error, error) {
		calls++
		if a.Intensity == nil || *a.Intensity != "locker" {
			t.Errorf("matcher did not observe the first phase")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 120*time.Second {
			t.Errorf("matcher needs a bounded context")
		}
		return context.DeadlineExceeded, context.DeadlineExceeded
	}
	for i, strategy := range []ConflictStrategy{StrategySkip, StrategyReplaceAll, StrategySkip} {
		data := &model.ActivityData{FileFormat: "fit", FileHash: "phase-order", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, HasGPS: true}
		id, _ := e.importNew(data, strategy)
		var intensity string
		var delivered, applied int
		var blocked bool
		err := e.db.Pool.QueryRow(e.ctx, `SELECT intensity,rule_unavailable_sources @> ARRAY['laps','segments'],
   (SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule'),
   (SELECT sum(times_applied) FROM automation_rules WHERE user_id=$1)
   FROM activities WHERE user_id=$1 AND id=$2`, e.user, id).Scan(&intensity, &blocked, &delivered, &applied)
		if err != nil || !blocked || intensity != "moderat" || delivered != 2 || calls != min(i+1, 2) || applied != calls*2 {
			t.Fatalf("%s intensity=%s blocked=%t delivered=%d calls=%d applied=%d err=%v", strategy, intensity, blocked, delivered, calls, applied, err)
		}
	}
}

func TestImportAggregateParentAndLegProvenance(t *testing.T) {
	e := newIVEnv(t)
	e.exec(`INSERT INTO automation_rules (user_id,name,trigger_event,is_active,conditions,actions)
 VALUES ($1,'Recording','on_import',true,'[{"field":"elapsed_time_s","op":"gt","value":0}]',
 '[{"action":"notify","params":{"template":"session"}}]')`, e.user)
	for _, strategy := range []ConflictStrategy{StrategySkip, StrategyReplaceAll, StrategySkip} {
		// Replacement must evaluate the rule again without repeating delivery.
		if strategy == StrategyReplaceAll {
			e.exec(`UPDATE automation_rules SET last_matched_count=0 WHERE user_id=$1 AND name='Recording'`, e.user)
		}
		legs := []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60},
			{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60},
		}
		if _, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "multisport-phases", "", "fit", "phases.fit", ImportMetadata{ConflictStrategy: strategy}); err != nil {
			t.Fatal(err)
		}
		var delivered, applied, matched int
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT times_applied,last_matched_count,(SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule')
    FROM automation_rules WHERE user_id=$1 AND name='Recording'`, e.user).Scan(&applied, &matched, &delivered); err != nil {
			t.Fatal(err)
		}
		if matched != 1 || applied != 3 || delivered != 3 {
			t.Fatalf("%s matched=%d applied=%d delivered=%d", strategy, matched, applied, delivered)
		}
	}
}

func TestImportReconcilesVirtualSportOnceAfterMatching(t *testing.T) {
	e := newIVEnv(t)
	probe := new(ivWeatherProbe)
	e.svc.Stage1Deps.Weather = probe
	e.exec(`INSERT INTO automation_rules(user_id,name,trigger_event,is_active,conditions,actions)
		VALUES ($1,'Reconcile','on_enrichment_complete',true,
		'[{"field":"detected_lap_count","op":"eq","value":0}]',
		'[{"action":"set_sport_type","params":{"sport_type":"cycling"}},
		  {"action":"set_virtual","params":{"virtual":true}},
		  {"action":"set_name","params":{"template":"Updated"}},
		  {"action":"set_intensity","params":{"intensity":"moderat"}},
		  {"action":"notify","params":{"template":"Changed"}}]')`, e.user)
	calls := 0
	e.svc.SegmentMatcher = func(ctx context.Context, a *model.Activity) (error, error) {
		calls++
		if calls == 1 && (a.IsVirtual || a.SportType != "running") ||
			calls == 2 && (!a.IsVirtual || a.SportType != "cycling") {
			t.Errorf("match %d got sport=%s virtual=%t", calls, a.SportType, a.IsVirtual)
		}
		return nil, e.db.SetRuleSourcesUnavailable(ctx, e.user, a.ID, false, "segments", "laps")
	}
	data := &model.ActivityData{
		FileHash: "reconcile", FileFormat: "fit", SportType: "running", HasGPS: true,
		StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60,
		StartLat: ivLat0, StartLng: ivLng0, Title: "Original",
		TrackPoints: []model.TrackPoint{{Lat: ivLat0, Lng: ivLng0}, {Lat: ivLat0 + 0.001, Lng: ivLng0}},
	}
	id, _ := e.importNew(data, StrategySkip)
	var clean bool
	var applied, delivered int
	err := e.db.Pool.QueryRow(e.ctx, `SELECT a.title='Updated' AND a.intensity='moderat' AND a.is_virtual AND a.sport_type='cycling'
		AND time_of_day IS NULL AND sunrise_at IS NULL AND sunset_at IS NULL
		AND NOT EXISTS(SELECT FROM activity_weather WHERE activity_id=a.id)
		AND NOT EXISTS(SELECT FROM heatmap_lines WHERE activity_id=a.id)
		AND NOT EXISTS(SELECT FROM heatmap_points WHERE activity_id=a.id),
		(SELECT times_applied FROM automation_rules WHERE user_id=a.user_id AND name='Reconcile'),
		(SELECT count(*) FROM notifications WHERE user_id=a.user_id AND category='rule')
		FROM activities a WHERE a.id=$1`, id).Scan(&clean, &applied, &delivered)
	if err != nil || !clean || calls != 2 || probe.calls != 1 || applied != 1 || delivered != 1 {
		t.Fatalf("clean=%v matches=%d weather=%d applied=%d notifications=%d err=%v", clean, calls, probe.calls, applied, delivered, err)
	}
}

func TestImportIncompleteSensorLinkStaysBlockedUntilReplacement(t *testing.T) {
	e := newIVEnv(t)
	d := &model.ActivityData{
		FileHash: "unlinked-sensor", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60,
		Sensors: []model.SensorRecord{{DeviceIndex: 1, SourceType: "antplus", AllDeviceTypes: []string{"heart_rate"}}},
	}
	for i, strategy := range []ConflictStrategy{StrategySkip, StrategyReplaceAll} {
		id, _ := e.importNew(d, strategy)
		var sensors, stream, segments bool
		err := e.db.Pool.QueryRow(e.ctx, `SELECT 'sensors'=ANY(rule_unavailable_sources), rule_unavailable_sources @> ARRAY['stops','ascents','intervals'], 'segments'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, id).Scan(&sensors, &stream, &segments)
		if err != nil || sensors != (i == 0) || !stream || segments {
			t.Fatalf("pass %d sensors=%t stream=%t segments=%t err=%v", i, sensors, stream, segments, err)
		}
		d.Sensors = nil
	}
}

func TestImportRetriesAbortedStreamTransactionBeforeDelivery(t *testing.T) {
	e := newIVEnv(t)
	e.exec(`INSERT INTO automation_rules(user_id,name,trigger_event,is_active,conditions,actions)
		VALUES ($1,'After retry','on_import',true,'[{"field":"sport_type","op":"eq","value":"cycling"}]',
		'[{"action":"notify","params":{"template":"Imported"}}]')`, e.user)
	// Sequence advancement survives rollback, so the first insert fails
	// with a deadlock and a subsequent attempt can succeed.
	fn := "retry_track_" + e.user[:8]
	e.exec(`CREATE SEQUENCE ` + fn + `_seq;
		CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF EXISTS (SELECT FROM activities WHERE id=NEW.activity_id AND user_id='` + e.user + `'::uuid) THEN
				IF nextval('` + fn + `_seq')=1 THEN RAISE EXCEPTION 'injected deadlock' USING ERRCODE='40P01'; END IF;
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_tracks FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() {
		e.exec(`DROP TRIGGER ` + fn + ` ON activity_tracks; DROP FUNCTION ` + fn + `(); DROP SEQUENCE ` + fn + `_seq`)
	})
	d := &model.ActivityData{
		FileHash: "stream-retry", FileFormat: "fit", SportType: "cycling", HasGPS: true,
		StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60,
		TrackPoints: []model.TrackPoint{{Lat: ivLat0, Lng: ivLng0}, {Lat: ivLat0 + 0.001, Lng: ivLng0}},
		Streams:     []model.StreamPoint{{Time: ivStart}, {Time: ivStart.Add(time.Minute)}},
	}
	id, _ := e.importNew(d, StrategySkip)
	var attempts, points, delivered int
	err := e.db.Pool.QueryRow(e.ctx, `SELECT last_value,
		(SELECT count(*) FROM activity_streams WHERE activity_id=$1),
		(SELECT count(*) FROM notifications WHERE user_id=$2 AND category='rule') FROM `+fn+`_seq`, id, e.user).Scan(&attempts, &points, &delivered)
	if err != nil || attempts != 2 || points != 2 || delivered != 1 {
		t.Fatalf("attempts=%d streams=%d deliveries=%d err=%v", attempts, points, delivered, err)
	}
}

func TestReplacementParserSnapshotAndGearHandoff(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	gear := uuid.NewString()
	e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES ($1,$2,'Road bike','bike','bike')`, gear, e.user)
	first := &model.ActivityData{
		FileHash: "parser-snapshot", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart,
		EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 123,
		AvgHeartRate: 123, MaxHeartRate: 142, MinHeartRate: 82, AvgPowerW: 130, MaxPowerW: 160,
		NormalizedPowerW: 137, AvgCadence: 72, MaxCadence: 84, AvgTemperatureC: 12,
		MinTemperatureC: new(8.0), MaxTemperatureC: new(16.0), TSS: 17.5, ImportGearIDs: []string{gear},
	}
	id, _ := e.importNew(first, StrategySkip)
	e.exec(`UPDATE activities SET intensity='locker',min_power_w=32,min_speed_ms=1 WHERE id=$1`, id)
	next := &model.ActivityData{
		FileHash: first.FileHash, FileFormat: "fit", SportType: "cycling", SubType: "mountain",
		StartedAt: ivStart, EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 120, DistanceM: 456,
		IsElectric: true, MinTemperatureC: new(0.0), MaxElevationM: 321, MinElevationM: 42,
	}
	r, err := e.svc.ProcessActivity(e.ctx, e.user, next, nil, ImportMetadata{ConflictStrategy: StrategyReplaceAll})
	if err != nil || !r.ShouldPostProcess() || r.ActivityID != id {
		t.Fatalf("replace: %+v, %v", r, err)
	}
	// A maintenance refresh between the two import calls must still see
	// the stable totals even though the activity lock is now available.
	if err := e.db.UpdateGearStatsOwnerVerified(e.ctx, gear); err != nil {
		t.Fatal(err)
	}
	checkGear := func(pending bool, elapsed int) {
		t.Helper()
		var marked bool
		var seconds int
		err := e.db.Pool.QueryRow(e.ctx, `SELECT g.id=ANY(a.rule_pending_gear_ids),g.total_time_s
			FROM activities a JOIN gear g ON g.user_id=a.user_id WHERE a.id=$1 AND g.id=$2`, id, gear).Scan(&marked, &seconds)
		if err != nil || marked != pending || seconds != elapsed {
			t.Fatalf("gear pending=%v seconds=%d, want %v/%d: %v", marked, seconds, pending, elapsed, err)
		}
	}
	checkGear(true, 60)
	if err := e.svc.PostProcess(e.ctx, e.user, id, next, "", "fit", "replacement.fit", r.Origin()); err != nil {
		t.Fatal(err)
	}
	checkGear(false, 120)
	var fresh bool
	err = e.db.Pool.QueryRow(e.ctx, `SELECT elapsed_time_s=120 AND ended_at=$2 AND sub_type='mountain'
		AND is_electric AND avg_heart_rate IS NULL AND min_heart_rate IS NULL AND max_heart_rate IS NULL
		AND avg_power_w IS NULL AND min_power_w IS NULL AND max_power_w IS NULL AND normalized_power_w IS NULL
		AND min_speed_ms IS NULL AND avg_cadence IS NULL AND max_cadence IS NULL AND avg_temperature_c IS NULL
		AND min_temperature_c=0 AND max_temperature_c IS NULL AND min_elevation_m=42 AND max_elevation_m=321
		AND tss IS NULL AND intensity IS NULL FROM activities WHERE id=$1`, id, next.EndedAt).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatalf("replacement retained old inputs or lost measured zero: %v", err)
	}
	e.exec(`UPDATE activities SET sport_type_is_manual=true WHERE id=$1`, id)
	next.SportType, next.SubType, next.IsElectric = "running", "", false
	next.TSS, next.AvgHeartRate, next.NormalizedPowerW = 17.5, 130, 195
	e.importNew(next, StrategyReplaceAll)
	err = e.db.Pool.QueryRow(e.ctx, `SELECT sport_type='cycling' AND sub_type='mountain' AND is_electric
		AND parsed_sport_type='running' AND parsed_sub_type IS NULL AND tss=17.5
		AND avg_heart_rate=130 AND normalized_power_w=195 FROM activities WHERE id=$1`, id).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatalf("replacement lost parser values or overwrote a manual sport: %v", err)
	}
}

func TestOtherPlatformMetadataGearOnlyOnEnrichment(t *testing.T) {
	e := newIVEnv(t)
	one, two := uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
		($1,$3,'Road bike','bike','bike'), ($2,$3,'City bike','bike','bike')`, one, two, e.user)
	data := &model.ActivityData{FileHash: "metadata-only", FileFormat: "fit", SportType: "cycling",
		StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60}
	id, _ := e.importNew(data, StrategySkip)
	check := func(strategy ConflictStrategy, status, gear, source string) {
		t.Helper()
		res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "strava", ConflictStrategy: strategy, StravaActivityID: 7654321})
		if err != nil || res.Status != status || res.ShouldPostProcess() || res.ActivityID != id {
			t.Fatalf("metadata result: %+v, %v", res, err)
		}
		var ok bool
		err = e.db.Pool.QueryRow(e.ctx, `SELECT g.gear_id=$2 AND g.source=$3 AND cardinality(a.rule_pending_gear_ids)=0
			AND NOT EXISTS(SELECT FROM notifications WHERE user_id=a.user_id AND category='rule')
			FROM activities a JOIN activity_gear_assignments g ON g.activity_id=a.id
			WHERE a.id=$1 AND g.role_key='primary'`, id, gear, source).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("expected gear %s from %s with no delivery: %v", gear, source, err)
		}
	}
	data.ImportGearIDs = []string{one}
	check(StrategySkip, "enriched", one, "import")
	data.ImportGearIDs = []string{two}
	check(StrategySkip, "skipped", one, "import")
	data.AvgHeartRate = 131
	check(StrategyEnrichMissing, "enriched", two, "import")
	e.exec(`UPDATE activity_gear_assignments SET source='user' WHERE activity_id=$1`, id)
	data.ImportGearIDs, data.MaxHeartRate = []string{one}, 165
	check(StrategyEnrichMissing, "enriched", two, "user")
}

func TestDuplicateReimportLinksGearWhenMissingAndKeepsExisting(t *testing.T) {
	e := newIVEnv(t)
	bike, shoes, otherBike := uuid.NewString(), uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
		($1,$4,'Road bike','bike.road','bike'),
		($2,$4,'Ride shoes','shoes','shoes'),
		($3,$4,'Other bike','bike','bike')`, bike, shoes, otherBike, e.user)

	// Initial import had unavailable gear source, so activity has no gear and
	// rule_unavailable_sources contains 'gear'.
	data := &model.ActivityData{
		FileHash: "reimport-gear-backfill", FileFormat: "fit", SportType: "cycling",
		StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60,
		ImportGearUnavailable: true,
	}
	id, _ := e.importNew(data, StrategySkip)
	var unavailable bool
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT 'gear'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, id).Scan(&unavailable); err != nil || !unavailable {
		t.Fatalf("expected initial gear unavailable marker, got %v (err=%v)", unavailable, err)
	}

	// Ignoring existing activities leaves the activity without gear.
	data.ImportGearUnavailable = false
	data.ImportGearIDs = []string{bike, shoes}
	res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategySkip})
	if err != nil || res.Status != "skipped" || res.ShouldPostProcess() || res.ActivityID != id {
		t.Fatalf("ignored duplicate = %+v, err=%v", res, err)
	}
	if assigned, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id); err != nil || len(assigned) != 0 {
		t.Fatalf("ignored duplicate received gear %#v: %v", assigned, err)
	}

	// A plain re-import without metadata changes links the resolved gear
	// (primary + worn) and clears the stale 'gear' marker.
	res, err = e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing})
	if err != nil || res.Status != "enriched" || res.ShouldPostProcess() || res.ActivityID != id {
		t.Fatalf("backfill result = %+v, err=%v", res, err)
	}
	assigned, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	roles := map[string]string{}
	for _, a := range assigned {
		roles[a.GearID] = a.RoleKey
	}
	if len(assigned) != 2 || roles[bike] != "primary" || roles[shoes] != "worn" {
		t.Fatalf("backfilled roles = %#v, want bike=primary and shoes=worn", roles)
	}
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT 'gear'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, id).Scan(&unavailable); err != nil || unavailable {
		t.Fatalf("expected gear unavailable marker cleared, got %v (err=%v)", unavailable, err)
	}

	// Subsequent re-import with a different gear leaves the activity untouched
	// because it already has gear.
	data.ImportGearIDs = []string{otherBike}
	res, err = e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing})
	if err != nil || res.Status != "skipped" {
		t.Fatalf("already-geared re-import = %+v (err=%v), want skipped", res, err)
	}
	assigned, err = e.db.ListActivityGearAssignments(e.ctx, e.user, id)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments after skip: %v", err)
	}
	if len(assigned) != 2 || assigned[0].GearID != bike {
		t.Fatalf("already-geared assignments changed to %#v", assigned)
	}
}

func TestNewImportGearHandoffExpiresAndRetryResumes(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	gear := uuid.NewString()
	e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES ($1,$2,'Road bike','bike','bike')`, gear, e.user)
	data := &model.ActivityData{
		FileHash: "gear-handoff", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart,
		EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 123,
	}
	meta := ImportMetadata{ConflictStrategy: StrategySkip}
	r, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
	if err != nil || !r.ShouldPostProcess() || r.Status != "created" {
		t.Fatalf("create: %+v, %v", r, err)
	}
	id := r.ActivityID
	// A direct assignment can arrive while the importer stores the file.
	if _, err := database.SetUserPrimaryGearTx(e.ctx, e.db.Pool, e.user, gear, []string{id}); err != nil {
		t.Fatal(err)
	}
	check := func(pending bool, seconds int) {
		t.Helper()
		if err := e.db.UpdateGearStatsOwnerVerified(e.ctx, gear); err != nil {
			t.Fatal(err)
		}
		var valid bool
		err := e.db.Pool.QueryRow(e.ctx, `SELECT (g.id=ANY(a.rule_pending_gear_ids))=$3
			AND g.total_time_s=$4 AND a.import_pending_hash=$5
			FROM activities a JOIN gear g ON a.user_id=g.user_id WHERE a.id=$1 AND g.id=$2`,
			id, gear, pending, seconds, data.FileHash).Scan(&valid)
		if err != nil || !valid {
			t.Fatalf("want pending=%v, seconds=%d with retry identity retained: %v", pending, seconds, err)
		}
	}
	check(true, 0)
	expire := func() {
		e.exec(`UPDATE activities SET rule_gear_handoff_until=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
	}
	expire()
	retry, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
	if err != nil || !retry.ShouldPostProcess() || retry.ActivityID != id {
		t.Fatalf("retry: %+v, %v", retry, err)
	}
	check(true, 0)
	expire()
	check(false, 60)
	if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "recording.fit", retry.Origin()); err != nil {
		t.Fatal(err)
	}
	var complete bool
	err = e.db.Pool.QueryRow(e.ctx, `SELECT import_pending_hash IS NULL AND cardinality(rule_pending_gear_ids)=0
		AND rule_gear_handoff_until IS NULL AND NOT ('processing'=ANY(rule_unavailable_sources)) FROM activities WHERE id=$1`, id).Scan(&complete)
	if err != nil || !complete {
		t.Fatalf("late postprocessing did not finish: %v", err)
	}
}

func TestImportPromotesSecondaryGearOnce(t *testing.T) {
	for _, scenario := range []string{"richer import", "active rule", "manual primary", "manual secondary"} {
		t.Run(scenario, func(t *testing.T) {
			e := newIVEnv(t)
			bike, shoes := uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$3,'Test bike','bike','bike'), ($2,$3,'Test shoes','shoes','shoes')`, bike, shoes, e.user)
			data := &model.ActivityData{FileHash: "promote-gear", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart,
				EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, ImportGearIDs: []string{bike}}
			id, _ := e.importNew(data, StrategySkip)
			e.exec(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source,quantity)
				VALUES ($1,$2,$3,'worn','import',1)`, e.user, id, shoes)
			wantRole, wantSource := "primary", "import"
			data.ImportGearIDs = []string{shoes}
			switch scenario {
			case "active rule":
				data.ImportGearIDs = []string{bike}
				wantSource = "rule"
				e.exec(`INSERT INTO automation_rules(user_id,name,trigger_event,is_active,apply_retroactively,conditions,actions)
					VALUES ($1,'Select shoes','on_import',true,true,'[{"field":"sport_type","op":"eq","value":"cycling"}]', $2::jsonb)`,
					e.user, `[{"action":"set_gear","params":{"gear_id":"`+shoes+`"}}]`)
			case "manual primary":
				e.exec(`UPDATE activity_gear_assignments SET source='user' WHERE activity_id=$1 AND gear_id=$2`, id, bike)
				wantRole = "worn"
			case "manual secondary":
				e.exec(`UPDATE activity_gear_assignments SET source='user' WHERE activity_id=$1 AND gear_id=$2`, id, shoes)
				wantRole, wantSource = "worn", "user"
			}
			data.ElapsedTimeS, data.MovingTimeS, data.DistanceM, data.ElevationGainM, data.ElevationLossM = 120, 110, 400, 12, 8
			data.EndedAt = ivStart.Add(2 * time.Minute)
			if got, _ := e.importNew(data, StrategyReplaceAll); got != id {
				t.Fatal("expected replacement")
			}
			var count int
			var ok bool
			err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*),bool_and(role_key=$3 AND source=$4)
				FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2`, id, shoes, wantRole, wantSource).Scan(&count, &ok)
			if err != nil || count != 1 || !ok {
				t.Errorf("shoes rows=%d, want one %s from %s: %v", count, wantRole, wantSource, err)
			}
			checkSingleGearUsage(t, e, id, shoes)
			if scenario == "manual primary" {
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT source='user' AND role_key='primary' FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2`, id, bike).Scan(&ok); err != nil || !ok {
					t.Fatal("manual primary changed", err)
				}
			}
		})
	}
}

func TestImportKeepsAssignmentsWhenAutomaticGearConflicts(t *testing.T) {
	for _, path := range []string{"imported gear", "import rule"} {
		t.Run(path, func(t *testing.T) {
			e := newIVEnv(t)
			bike, shoes := uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$3,'Test bike','bike','bike'), ($2,$3,'Test shoes','shoes','shoes')`, bike, shoes, e.user)
			data := &model.ActivityData{FileHash: "gear-conflict", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart,
				EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, ImportGearIDs: []string{bike}}
			id, status := e.importNew(data, StrategySkip)
			if status != "created" {
				t.Fatalf("initial import status=%q, want created", status)
			}
			e.exec(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source,distance_m_override)
				VALUES ($1,$2,$3,'worn','import',120), ($1,$2,$3,'carried','import',240)`, e.user, id, shoes)
			var assignmentsBefore string
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT jsonb_agg(to_jsonb(g) ORDER BY g.id)::text
				FROM activity_gear_assignments g WHERE activity_id=$1`, id).Scan(&assignmentsBefore); err != nil {
				t.Fatalf("snapshot gear assignments: %v", err)
			}
			if path == "import rule" {
				e.exec(`INSERT INTO automation_rules(user_id,name,trigger_event,is_active,apply_retroactively,conditions,actions)
					VALUES ($1,'Select shoes','on_import',true,true,'[{"field":"sport_type","op":"eq","value":"cycling"}]', $2::jsonb)`,
					e.user, `[{"action":"set_gear","params":{"gear_id":"`+shoes+`"}},{"action":"set_intensity","params":{"intensity":"locker"}}]`)
			} else {
				data.ImportGearIDs = []string{shoes}
			}
			data.ElapsedTimeS, data.MovingTimeS, data.DistanceM, data.ElevationGainM, data.ElevationLossM = 120, 110, 400, 12, 8
			data.EndedAt = ivStart.Add(2 * time.Minute)
			if got, status := e.importNew(data, StrategyReplaceAll); got != id || status != "replaced" {
				t.Fatalf("replacement id=%q status=%q, want %q/replaced", got, status, id)
			}
			var complete bool
			err := e.db.Pool.QueryRow(e.ctx, `SELECT elapsed_time_s=120 AND ended_at=$2
				AND import_pending_hash IS NULL AND cardinality(rule_pending_gear_ids)=0
				AND rule_gear_handoff_until IS NULL AND NOT ('processing'=ANY(rule_unavailable_sources))
				AND (NOT $3::boolean OR intensity='locker')
				FROM activities WHERE id=$1`, id, data.EndedAt, path == "import rule").Scan(&complete)
			if err != nil || !complete {
				t.Fatalf("replacement did not update and finalize the activity or apply the independent rule action: %v", err)
			}
			var intact bool
			err = e.db.Pool.QueryRow(e.ctx, `SELECT count(*)=3 AND
				count(*) FILTER (WHERE gear_id=$2 AND role_key='primary' AND source='import')=1 AND
				count(*) FILTER (WHERE gear_id=$3 AND role_key='worn' AND source='import' AND distance_m_override=120)=1 AND
				count(*) FILTER (WHERE gear_id=$3 AND role_key='carried' AND source='import' AND distance_m_override=240)=1 AND
				jsonb_agg(to_jsonb(g) ORDER BY g.id)=$4::jsonb
				FROM activity_gear_assignments g WHERE activity_id=$1`, id, bike, shoes, assignmentsBefore).Scan(&intact)
			if err != nil || !intact {
				t.Fatalf("conflicting automatic assignment changed existing gear: %v", err)
			}
		})
	}
}

func checkSingleGearUsage(t *testing.T, e *ivEnv, id, gear string) {
	t.Helper()
	var ok bool
	err := e.db.Pool.QueryRow(e.ctx, `SELECT g.total_activities=1 AND g.total_time_s=coalesce(a.timer_time_s,a.moving_time_s,a.elapsed_time_s)
		AND g.total_moving_time_s=coalesce(a.moving_time_s,0) AND g.total_distance_m=coalesce(a.distance_m,0)
		AND g.total_elevation_gain_m=coalesce(a.elevation_gain_m,0) AND g.total_elevation_loss_m=coalesce(a.elevation_loss_m,0)
		FROM activities a JOIN gear g ON g.user_id=a.user_id WHERE a.id=$1 AND g.id=$2`, id, gear).Scan(&ok)
	if err != nil || !ok {
		t.Errorf("expected exactly one activity's usage: %v", err)
	}
}

// An import does not run again when only the training load failed, so the
// activity is queued.
func TestImportQueuesFailedTrainingLoad(t *testing.T) {
	e := newIVEnv(t)
	ref := ivReference(t, ivStart)
	e.svc.PMC = &pmc.Service{DB: &database.DB{Pool: testdb.OpenFailing(t, "FROM training_zones")}}
	id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, "load-"+uuid.NewString()), StrategySkip)
	var queued, unavailable bool
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue q WHERE q.activity_id = a.id AND q.recompute_derived),
		       'load' = ANY(a.rule_unavailable_sources)
		FROM activities a WHERE a.id = $1`, id).Scan(&queued, &unavailable); err != nil {
		t.Fatal(err)
	}
	if !queued || !unavailable {
		t.Errorf("queued = %v, load unavailable = %v; want both", queued, unavailable)
	}
}
