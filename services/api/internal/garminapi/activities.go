package garminapi

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// MaxPage is the longest page of SearchActivities. Garmin documents no limit
// but answers longer pages with a server error.
const MaxPage = 200

// ActivityTypes returns the kinds of sport. Tried with a real account.
func (s *Session) ActivityTypes(ctx context.Context) ([]SimpleActivityType, error) {
	return getList[SimpleActivityType](ctx, s, "/activity-service/activity/activityTypes/simple", nil)
}

// ActivitySearch selects activities. Only Limit is required, the zero value of
// every other field selects nothing.
type ActivitySearch struct {
	Start int // entries to leave out
	Limit int // 1 to MaxPage

	SortBy    string // a field of Activity, by default the local start
	Ascending bool   // by default the newest come first

	// WithLegs also lists the legs of multisport activities.
	WithLegs bool
	Favorite *bool
	Text     string // in name and description

	Type             string // key of a parent type
	SubType          string // key of a type with a parent
	ExcludedSubTypes []string
	EventType        string
	RequiredFields   []string // fields that must have a value

	// Local calendar days of the start, both included.
	From, To time.Time

	// Limits are included. Distance and elevation are in meters, times in
	// seconds, power in watts and depth in centimeters.
	MinDistance, MaxDistance     *int64
	MinDuration, MaxDuration     *int64 // timer time
	MinElapsed, MaxElapsed       *int64 // with breaks
	MinElevation, MaxElevation   *int64
	MinAvgPower                  *int64
	MinMaxDepth, MaxMaxDepth     *int64 // greatest depth of a dive
	MinBottomTime, MaxBottomTime *int64
	DecompressionDive            *bool
	StartArea                    *Area
}

// Area is a box in decimal degrees.
type Area struct{ North, East, South, West float64 }

func (a ActivitySearch) query() (url.Values, error) {
	if a.Start < 0 || a.Limit < 1 || a.Limit > MaxPage {
		return nil, fmt.Errorf("%w: page of %d entries from %d on", ErrInvalidRequest, a.Limit, a.Start)
	}
	if !a.From.IsZero() && !a.To.IsZero() {
		if _, _, err := period(a.From, a.To, 0); err != nil {
			return nil, err
		}
	}
	q := url.Values{
		"start": {strconv.Itoa(a.Start)}, "limit": {strconv.Itoa(a.Limit)},
		"sortOrder": {"desc"}, "excludeChildren": {strconv.FormatBool(!a.WithLegs)},
	}
	if a.Ascending {
		q.Set("sortOrder", "asc")
	}
	if a.Favorite != nil {
		q.Set("favorite", "0")
		if *a.Favorite {
			q.Set("favorite", "1")
		}
	}
	for name, value := range map[string]string{
		"sortBy": a.SortBy, "search": a.Text, "activityType": a.Type, "activitySubType": a.SubType, "eventType": a.EventType,
	} {
		if value != "" {
			q.Set(name, value)
		}
	}
	for name, values := range map[string][]string{"excludedActivitySubType": a.ExcludedSubTypes, "requiredField": a.RequiredFields} {
		if len(values) > 0 {
			q[name] = values
		}
	}
	for name, date := range map[string]time.Time{"startDate": a.From, "endDate": a.To} {
		if !date.IsZero() {
			q.Set(name, day(date))
		}
	}
	for name, limit := range map[string]*int64{
		"minDistance": a.MinDistance, "maxDistance": a.MaxDistance,
		"minDuration": a.MinDuration, "maxDuration": a.MaxDuration,
		"minElapsedDuration": a.MinElapsed, "maxElapsedDuration": a.MaxElapsed,
		"minElevation": a.MinElevation, "maxElevation": a.MaxElevation,
		"minAvgPower":   a.MinAvgPower,
		"lowerMaxDepth": a.MinMaxDepth, "upperMaxDepth": a.MaxMaxDepth,
		"minBottomTime": a.MinBottomTime, "maxBottomTime": a.MaxBottomTime,
	} {
		if limit != nil {
			q.Set(name, strconv.FormatInt(*limit, 10))
		}
	}
	if a.DecompressionDive != nil {
		q.Set("decoDive", strconv.FormatBool(*a.DecompressionDive))
	}
	if area := a.StartArea; area != nil {
		for name, degrees := range map[string]float64{
			"upperLatitude": area.North, "rightLongitude": area.East, "lowerLatitude": area.South, "leftLongitude": area.West,
		} {
			q.Set(name, strconv.FormatFloat(degrees, 'f', -1, 64))
		}
	}
	return q, nil
}

// ActivityPage is a part of a list of activities.
type ActivityPage struct {
	Activities []Activity
	// Unusable counts entries without an ID or a local start. They take a place
	// in the list, so the next page starts after them too.
	Unusable int
}

// SearchActivities returns one page of the activities. Tried with a real
// account: pages, the period and the order. Right after the last entry the page
// is empty, far behind it Garmin answers ErrBadRequest.
func (s *Session) SearchActivities(ctx context.Context, search ActivitySearch) (ActivityPage, error) {
	query, err := search.query()
	if err != nil {
		return ActivityPage{}, err
	}
	list, err := getList[Activity](ctx, s, "/activitylist-service/activities/search/activities", query)
	if err != nil {
		return ActivityPage{}, err
	}
	if len(list) > search.Limit {
		return ActivityPage{}, fmt.Errorf("%w: more activities than asked for", ErrUnexpected)
	}
	var page ActivityPage
	for _, a := range list {
		if a.ActivityID == nil || a.StartTimeLocal == "" {
			page.Unusable++
			continue
		}
		page.Activities = append(page.Activities, a)
	}
	if page.Unusable > 0 && len(page.Activities) == 0 {
		return ActivityPage{}, fmt.Errorf("%w: activities without ID or start", ErrUnexpected)
	}
	return page, nil
}

// Activity returns the details of an activity. Tried with a real account.
func (s *Session) Activity(ctx context.Context, id int64) (*ActivityDetail, error) {
	return getObject[ActivityDetail](ctx, s, activityPath("/activity-service/activity/", id), nil)
}

// ActivityWorkouts returns the workouts done during an activity. Tried with
// a real account; the form of an entry follows the description only.
func (s *Session) ActivityWorkouts(ctx context.Context, id int64) ([]ActivityWorkout, error) {
	return getList[ActivityWorkout](ctx, s, activityPath("/activity-service/activity/", id)+"/workouts", nil)
}

// ActivityFile returns the recording of an activity as it was uploaded, or as
// Garmin converted it. limit is the most bytes of the archive and of its
// content. Without a file it is ErrNoRecording, for an unknown ID ErrNotFound.
// Tried with a real account.
func (s *Session) ActivityFile(ctx context.Context, id, limit int64) (Recording, error) {
	if limit < 1 || limit == math.MaxInt64 { // do asks for one byte more
		return Recording{}, fmt.Errorf("%w: limit of %d bytes", ErrInvalidRequest, limit)
	}
	archive, err := s.client.do(ctx, http.MethodGet, activityPath("/download-service/files/activity/", id), nil, s.authorize, limit, fileTimeout)
	if err != nil {
		return Recording{}, err
	}
	if archive == nil {
		return Recording{}, ErrNoRecording
	}
	if !bytes.HasPrefix(archive, []byte("PK")) { // every ZIP archive, also an empty one
		return Recording{}, fmt.Errorf("%w: no archive", ErrUnexpected)
	}
	return unpack(archive, limit)
}

// WellnessActivities returns summaries of wellness activities such as breathing
// exercises, for any period. Tried with a real account; the form of an entry
// follows the description only.
func (s *Session) WellnessActivities(ctx context.Context, first, last time.Time) ([]WellnessActivitySummary, error) {
	return getDays[WellnessActivitySummary](ctx, s, "/wellnessactivity-service/activity/summary/range", first, last, 0)
}

func activityPath(prefix string, id int64) string { return prefix + strconv.FormatInt(id, 10) }
