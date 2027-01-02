package database

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
)

// yearWeeks is the number of weeks of a year here: the first has its days 1 to 7,
// and the last also takes the one or two days left over. So the weeks of all
// years begin on the same day of the year, and their sums are those of the year.
const yearWeeks = 52

func yearWeek(day time.Time) int { return min((day.YearDay()-1)/7+1, yearWeeks) }

// YearRidge has the sums of all years with outings up to today, the newest first.
type YearRidge struct {
	// Today is the present day of the account.
	Today string      `json:"today"`
	Years []RidgeYear `json:"years"`
	// Tours are the biggest outings of the weeks, the newest first.
	Tours []RidgeTour `json:"tours"`
}

// RidgeYear has the sums of a year.
type RidgeYear struct {
	Year  int          `json:"year"`
	Total TrainingSums `json:"total"`
	// SameDay are the sums up to the present day of the year.
	SameDay TrainingSums `json:"same_day"`
	// Weeks are those with outings, in order.
	Weeks []RidgeWeek `json:"weeks"`
}

// RidgeWeek has the sums of a week of a year, see yearWeeks.
type RidgeWeek struct {
	Week int `json:"week"`
	TrainingSums
	// The ids of the outings with the most ascent and descent. The longer one
	// comes first if they are equal, by distance and then by time.
	MostAscent  string `json:"most_ascent"`
	MostDescent string `json:"most_descent"`
}

// RidgeTour has what names an outing, and its values without lift rides.
type RidgeTour struct {
	ID            string  `json:"id"`
	Title         *string `json:"title"`
	DisplayTitle  *string `json:"display_title,omitempty"`
	TitleAuto     *string `json:"title_auto,omitempty"`
	TitleIsManual bool    `json:"title_is_manual"`
	// Date is the local day on which it began.
	Date       string  `json:"date"`
	SportType  string  `json:"sport_type"`
	SubType    *string `json:"sub_type,omitempty"`
	IsElectric bool    `json:"is_electric"`
	TrainingSums
}

type ridgeOuting struct {
	id  string
	day time.Time
	TrainingSums
}

func (o *ridgeOuting) bigger(than *ridgeOuting, measure func(*ridgeOuting) float64) bool {
	return than == nil || cmp.Or(
		cmp.Compare(measure(o), measure(than)),
		cmp.Compare(o.DistanceM, than.DistanceM),
		cmp.Compare(o.MovingTimeS, than.MovingTimeS),
		// Any fixed order, so that the answer stays the same.
		cmp.Compare(o.id, than.id),
	) > 0
}

// GetYearRidge sums the outings of each week of all years. An outing counts as a
// whole on the local day it began, as in the totals of a year.
func (db *DB) GetYearRidge(ctx context.Context, userID string) (*YearRidge, error) {
	return db.yearRidge(ctx, userID, time.Now())
}

func (db *DB) yearRidge(ctx context.Context, userID string, now time.Time) (*YearRidge, error) {
	var ridge *YearRidge
	err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		profile, err := readRequestAccountProfile(ctx, tx)
		if err != nil {
			return err
		}
		today := CalendarDay(now.In(profile.Location))
		outings, err := ridgeOutings(ctx, tx, accountID, cal, today)
		if err != nil {
			return err
		}
		var biggest map[string]*ridgeOuting
		ridge, biggest = sumYearRidge(outings, today)
		return loadRidgeTours(ctx, tx, accountID, biggest, ridge)
	})
	if err != nil {
		return nil, fmt.Errorf("get year ridge: %w", err)
	}
	return ridge, nil
}

// ridgeOutings returns all outings up to today, the newest day first.
func ridgeOutings(ctx context.Context, tx pgx.Tx, accountID string, cal OutingCalendar, today time.Time) ([]ridgeOuting, error) {
	var filter OutingFilter
	filter.LocalDates(calendar.Range{To: today.Format(time.DateOnly)})
	filter = cal.Apply(filter)
	rows, err := tx.Query(ctx, `WITH `+CountedOutingsSQL(CountingTotals, filter)+`
		SELECT id::text, outing_day,
		       COALESCE(moving_time_s, 0)::bigint, COALESCE(net_distance_m, 0),
		       COALESCE(net_elevation_gain_m, 0), COALESCE(net_elevation_loss_m, 0),
		       (net_distance_m < distance_m) IS TRUE,
		       (net_elevation_gain_m < elevation_gain_m) IS TRUE,
		       (net_elevation_loss_m < elevation_loss_m) IS TRUE
		FROM outings ORDER BY outing_day DESC, id`, filter.QueryArgs(accountID)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ridgeOuting, error) {
		o := ridgeOuting{Activities: 1}
		err := row.Scan(&o.id, &o.day, &o.MovingTimeS, &o.DistanceM, &o.ElevationGainM, &o.ElevationLossM,
			&o.LiftsDeducted.Distance, &o.LiftsDeducted.Ascent, &o.LiftsDeducted.Descent)
		return o, err
	})
}

// sumYearRidge sums outings with the newest day first. It also returns the
// biggest ones of the weeks by their id.
func sumYearRidge(outings []ridgeOuting, today time.Time) (*YearRidge, map[string]*ridgeOuting) {
	ridge := &YearRidge{Today: today.Format(time.DateOnly), Years: []RidgeYear{}, Tours: []RidgeTour{}}
	biggest := make(map[string]*ridgeOuting)
	// In a year without 29 February, that day stands for the 28th.
	isLater := func(day time.Time) bool {
		return cmp.Or(cmp.Compare(day.Month(), today.Month()), cmp.Compare(day.Day(), today.Day())) > 0
	}
	for len(outings) > 0 {
		year := RidgeYear{Year: outings[0].day.Year()}
		var weeks [yearWeeks]struct {
			sums                    TrainingSums
			mostAscent, mostDescent *ridgeOuting
		}
		count := 0
		for ; count < len(outings) && outings[count].day.Year() == year.Year; count++ {
			o := &outings[count]
			year.Total.add(o.TrainingSums)
			if !isLater(o.day) {
				year.SameDay.add(o.TrainingSums)
			}
			week := &weeks[yearWeek(o.day)-1]
			week.sums.add(o.TrainingSums)
			if o.bigger(week.mostAscent, func(o *ridgeOuting) float64 { return o.ElevationGainM }) {
				week.mostAscent = o
			}
			if o.bigger(week.mostDescent, func(o *ridgeOuting) float64 { return o.ElevationLossM }) {
				week.mostDescent = o
			}
		}
		for i, week := range weeks {
			if week.sums.Activities == 0 {
				continue
			}
			biggest[week.mostAscent.id], biggest[week.mostDescent.id] = week.mostAscent, week.mostDescent
			year.Weeks = append(year.Weeks, RidgeWeek{
				Week: i + 1, TrainingSums: week.sums, MostAscent: week.mostAscent.id, MostDescent: week.mostDescent.id,
			})
		}
		ridge.Years = append(ridge.Years, year)
		outings = outings[count:]
	}
	return ridge, biggest
}

func loadRidgeTours(ctx context.Context, tx pgx.Tx, accountID string, biggest map[string]*ridgeOuting, ridge *YearRidge) error {
	ids := make([]string, 0, len(biggest))
	for id := range biggest {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.title, NULLIF(`+ActivityDisplayTitleSQL("a")+`, ''), a.title_auto,
		       COALESCE(a.title_is_manual, false), a.sport_type, a.sub_type, COALESCE(a.is_electric, false)
		FROM activities a
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		ORDER BY a.started_at DESC, a.id`, accountID, ids)
	if err != nil {
		return err
	}
	ridge.Tours, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (RidgeTour, error) {
		var tour RidgeTour
		if err := row.Scan(&tour.ID, &tour.Title, &tour.DisplayTitle, &tour.TitleAuto, &tour.TitleIsManual,
			&tour.SportType, &tour.SubType, &tour.IsElectric); err != nil {
			return tour, err
		}
		outing := biggest[tour.ID]
		tour.Date, tour.TrainingSums = outing.day.Format(time.DateOnly), outing.TrainingSums
		return tour, nil
	})
	return err
}
