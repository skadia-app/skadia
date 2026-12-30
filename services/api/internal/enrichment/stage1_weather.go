package enrichment

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func runStage1Weather(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, asyncWeather bool, weatherFetcher WeatherFetcher) {
	// Weather enrichment — case-based, 1–2 readings stored in activity_weather.
	// Streams are not yet available here, so summit/midpoint GPS is unknown.
	// Stream-Refinement (summit/midpoint GPS) runs in service.go after stream insert.
	// Skip virtual activities — GPS is simulated, weather at virtual location is irrelevant.
	if hasStartPosition(data) && !data.StartedAt.IsZero() && !data.IsVirtual {
		if asyncWeather {
			// Import path: tracked by shutdown supervisor so graceful shutdown
			// cancels in-flight weather fetches and waits for clean exit.
			shutdown.Go("weather-enrichment:"+activityID, func(bgCtx context.Context) {
				work, err := db.ActivityWork(dbaccount.InheritWork(bgCtx, ctx), activityID, userID)
				if err != nil {
					slog.Warn("stage1: resolve weather activity", "activity_id", activityID, "error", err)
					return
				}
				fetchAndInsertWeather(work, db, userID, activityID, data, weatherFetcher)
			})
		} else {
			fetchAndInsertWeather(ctx, db, userID, activityID, data, weatherFetcher)
		}
	}
}

func fetchAndInsertWeather(parentCtx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, weather WeatherFetcher) {
	if weather == nil {
		weather = defaultWeatherFetcher{}
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()

	var minElevPtr, maxElevPtr *float64
	if data.MinElevationM != 0 {
		v := data.MinElevationM
		minElevPtr = &v
	}
	if data.MaxElevationM != 0 {
		v := data.MaxElevationM
		maxElevPtr = &v
	}
	weatherReqs := BuildWeatherRequests(
		data.StartLat, data.StartLng, data.StartedAt,
		data.ElapsedTimeS,
		minElevPtr, maxElevPtr,
		nil, nil, 0, // summit point not yet known
		0, 0, 0, // midpoint GPS not yet known
		nil, nil,
		model.DefaultWeatherPrefs(),
	)
	if len(weatherReqs) == 0 {
		return
	}
	readings, err := weather.FetchReadings(ctx, weatherReqs)
	if err != nil {
		slog.Warn("stage1: weather fetch failed (non-fatal)", "activity_id", activityID, "error", err)
		return
	}
	prefs, err := db.GetWeatherPrefs(ctx, userID)
	if err == nil {
		err = db.ReplaceActivityWeather(ctx, userID, activityID, readings, prefs.AutoTags)
	}
	if err != nil {
		slog.Warn("stage1: weather update failed", "activity_id", activityID, "error", err)
	}
}

// RefreshImportWeather uses the committed stream and replaces weather and tags
// exactly once, including successful empty and non-applicable results.
func RefreshImportWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return refreshWeather(parent, db, userID, activityID, data, deps, false)
}

// RefreshBackfillWeather also accepts a non-GPS activity with a verified
// location tag. Such activities get one reading at the start time.
func RefreshBackfillWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	return refreshWeather(parent, db, userID, activityID, data, deps, true)
}

func refreshWeather(parent context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps, allowLocationTag bool) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if (!data.HasGPS && !allowLocationTag) || !usableLocation(data) {
		return db.ReplaceActivityWeather(ctx, userID, activityID, nil, false)
	}
	settings, err := db.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return err
	}
	if !settings.EnableWeatherEnrichment {
		return errors.New("weather enrichment disabled")
	}
	prefs, err := db.GetWeatherPrefs(ctx, userID)
	if err != nil {
		return err
	}
	var reqs []WeatherRequest
	if data.HasGPS {
		reqs, err = trackWeatherRequests(ctx, db, activityID, data, prefs)
		if err != nil {
			return err
		}
	} else {
		reqs = []WeatherRequest{{ReadingType: "single", Lat: data.StartLat, Lng: data.StartLng, At: data.StartedAt}}
	}
	weather, _ := resolveStage1Deps(deps)
	readings, err := weather.FetchReadings(ctx, reqs)
	if err != nil {
		return err
	}
	return db.ReplaceActivityWeather(ctx, userID, activityID, readings, prefs.AutoTags)
}

func trackWeatherRequests(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData, prefs model.WeatherPrefs) ([]WeatherRequest, error) {
	var minPtr, maxPtr *float64
	if data.MinElevationM != 0 {
		v := data.MinElevationM
		minPtr = &v
	}
	if data.MaxElevationM != 0 {
		v := data.MaxElevationM
		maxPtr = &v
	}

	var summitLat, summitLng *float64
	var summitAlt float64
	var summitAt *time.Time
	var midLat, midLng, midMeanAlt float64
	var midAt *time.Time

	c := DetermineWeatherCase(data.ElapsedTimeS, data.MinElevationM, data.MaxElevationM, prefs)
	if c == CaseMountain {
		if slat, slng, salt, sat, ok, err := summitPointForWeather(ctx, db.Pool, activityID); err != nil {
			return nil, err
		} else if ok {
			summitLat, summitLng, summitAlt = &slat, &slng, salt
			summitAt = &sat
		}
	}
	if c == CaseMountain || c == CaseLong {
		if mlat, mlng, malt, mat, ok, err := midpointGPSForWeather(ctx, db.Pool, activityID); err != nil {
			return nil, err
		} else if ok {
			midLat, midLng, midMeanAlt = mlat, mlng, malt
			midAt = &mat
		}
	}

	return BuildWeatherRequests(
		data.StartLat, data.StartLng, data.StartedAt,
		data.ElapsedTimeS, minPtr, maxPtr,
		summitLat, summitLng, summitAlt,
		midLat, midLng, midMeanAlt,
		summitAt, midAt,
		prefs,
	), nil
}
