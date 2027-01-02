package tools

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

// Only the results cross into the reader. The account, quota keys, windows
// and limits are chosen here, independently of tool input.
type readServices struct {
	day                         func() (time.Time, error)
	peekWeather, consumeWeather func() map[string]any
	places                      placeQuota
	references                  routeReferences
	// changes returns the changes of the calling program.
	changes func(requestID string) ([]OperationStatus, error)
}

type placeQuota struct {
	check, allow func() geosearch.QuotaState
}

func (q placeQuota) Check(context.Context, string) geosearch.QuotaState { return q.check() }
func (q placeQuota) Allow(context.Context, string) geosearch.QuotaState { return q.allow() }

func bindReadServices(ctx context.Context, deps *Deps, userID string) *readServices {
	var references routeReferences = accountReferences{ctx: ctx, db: deps.DB, userID: userID}
	if calledFromOutside(ctx) {
		references = noReferences{}
	}
	return &readServices{
		day: func() (time.Time, error) { return statisticsToday(ctx, deps, userID) },
		peekWeather: func() map[string]any {
			return peekLiveWeatherQuota(ctx, deps, userID, liveWeatherConfigFromEnv(), time.Now().UTC())
		},
		consumeWeather: func() map[string]any {
			return consumeLiveWeatherQuota(ctx, deps, userID, liveWeatherConfigFromEnv(), time.Now().UTC())
		},
		places: placeQuota{
			check: func() geosearch.QuotaState { return geocodePlaceQuota(deps).Check(ctx, userID) },
			allow: func() geosearch.QuotaState { return geocodePlaceQuota(deps).Allow(ctx, userID) },
		},
		references: references,
	}
}
