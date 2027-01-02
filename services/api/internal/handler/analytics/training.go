package analytics

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// ---------------------------------------------------------------------------
// PMC
// ---------------------------------------------------------------------------

// PMCResponse is the full response for the Performance Management Chart endpoint.
type PMCResponse struct {
	Days                   []model.PMCDay `json:"days"`
	ACWR                   float64        `json:"acwr"`
	ACWRStatus             string         `json:"acwr_status"`
	ACWRTrend              float64        `json:"acwr_trend"`
	RampRate               float64        `json:"ramp_rate"`
	Monotony               float64        `json:"monotony"`
	Strain                 float64        `json:"strain"`
	Projection             []model.PMCDay `json:"projection"`
	UsingDefaultThresholds bool           `json:"using_default_thresholds"`
	DefaultThresholdFields []string       `json:"default_threshold_fields,omitempty"`
}

func (r PMCResponse) MarshalJSON() ([]byte, error) {
	type response PMCResponse
	if r.Days == nil {
		r.Days = []model.PMCDay{}
	}
	if r.Projection == nil {
		r.Projection = []model.PMCDay{}
	}
	return json.Marshal(response(r))
}

// PMCSplitResponse is returned when split_by_sport=true. The Series map contains
// one entry per sport_group (e.g. "__combined__", "cycling", "running"). Sport-specific
// series carry CTL and TSB; ATL is only meaningful on the combined series (Friel: fatigue
// is cross-sport), so sport-specific rows retain the ATL stored in pmc_daily (which
// equals 0 for sport-specific rows as they are computed without a separate ATL EWMA).
type PMCSplitResponse struct {
	Series                 map[string][]model.PMCDay `json:"series"`
	ACWR                   float64                   `json:"acwr"`
	ACWRStatus             string                    `json:"acwr_status"`
	ACWRTrend              float64                   `json:"acwr_trend"`
	RampRate               float64                   `json:"ramp_rate"`
	Monotony               float64                   `json:"monotony"`
	Strain                 float64                   `json:"strain"`
	Projection             []model.PMCDay            `json:"projection"`
	UsingDefaultThresholds bool                      `json:"using_default_thresholds"`
	DefaultThresholdFields []string                  `json:"default_threshold_fields,omitempty"`
}

func (r PMCSplitResponse) MarshalJSON() ([]byte, error) {
	type response PMCSplitResponse
	if r.Series == nil {
		r.Series = map[string][]model.PMCDay{}
	}
	if r.Projection == nil {
		r.Projection = []model.PMCDay{}
	}
	return json.Marshal(response(r))
}

func getAcwrStatus(acwr float64) string {
	switch {
	case acwr < 0.8:
		return "reduced"
	case acwr < 1.3:
		return "optimal"
	case acwr <= 1.5:
		return "overreach"
	default:
		return "danger"
	}
}

// calcMonotony computes Training Monotony for the last n days of TSS values.
// Returns 0 if the mean is 0 or fewer than 2 data points.
func calcMonotony(tssSlice []float64) float64 {
	n := len(tssSlice)
	if n < 2 {
		return 0
	}
	var sum float64
	for _, v := range tssSlice {
		sum += v
	}
	mean := sum / float64(n)
	if mean == 0 {
		return 0
	}
	var variance float64
	for _, v := range tssSlice {
		d := v - mean
		variance += d * d
	}
	stddev := math.Sqrt(variance / float64(n-1))
	if stddev == 0 {
		return 0
	}
	return mean / stddev
}

// ewmaProjection projects CTL/ATL/TSB forward using the EWMA model
// with assumed daily TSS = average of last 7 days.
func ewmaProjection(days []model.PMCDay, horizon int) []model.PMCDay {
	if len(days) < 7 {
		return nil
	}
	var sumTSS float64
	for _, d := range days[len(days)-7:] {
		sumTSS += d.TSS
	}
	avgTSS := sumTSS / 7

	lastDay := days[len(days)-1]
	ctl := lastDay.CTL
	atl := lastDay.ATL
	lastDate, err := time.Parse("2006-01-02", lastDay.Date)
	if err != nil {
		return nil
	}

	ctlDecay := math.Exp(-1.0 / 42.0)
	ctlFactor := 1 - ctlDecay
	atlDecay := math.Exp(-1.0 / 7.0)
	atlFactor := 1 - atlDecay

	projection := make([]model.PMCDay, horizon)
	for i := range horizon {
		tsb := ctl - atl
		ctl = ctl*ctlDecay + avgTSS*ctlFactor
		atl = atl*atlDecay + avgTSS*atlFactor
		projection[i] = model.PMCDay{
			Date: lastDate.AddDate(0, 0, i+1).Format("2006-01-02"),
			CTL:  math.Round(ctl*100) / 100,
			ATL:  math.Round(atl*100) / 100,
			TSB:  math.Round(tsb*100) / 100,
		}
	}
	return projection
}

type pmcSummary struct {
	ACWR       float64
	ACWRStatus string
	ACWRTrend  float64
	RampRate   float64
	Monotony   float64
	Strain     float64
	Projection []model.PMCDay
}

// summarizePMC derives the dashboard metrics from the combined daily series.
func summarizePMC(days []model.PMCDay) pmcSummary {
	if len(days) == 0 {
		return pmcSummary{}
	}
	lastDay := days[len(days)-1]
	var previousCTL float64
	if len(days) >= 8 {
		previousCTL = days[len(days)-8].CTL
	}

	// Monotony and strain use the last seven rows, including zero-load days.
	var tss [7]float64
	last7TSS := tss[:min(7, len(days))]
	var weekTSS float64
	for i, day := range days[len(days)-len(last7TSS):] {
		last7TSS[i] = day.TSS
		weekTSS += day.TSS
	}
	monotony := calcMonotony(last7TSS)

	// The rolling-average ratio uses calendar days, not row offsets.
	dailyTSS := make(map[string]float64)
	for _, day := range days {
		dailyTSS[day.Date] = day.TSS
	}
	lastDate, _ := time.Parse("2006-01-02", lastDay.Date)
	summary := pmcSummary{
		ACWR:       pmc.CalcACWR_RA(dailyTSS, lastDate),
		RampRate:   math.Round((lastDay.CTL-previousCTL)*100) / 100,
		Monotony:   math.Round(monotony*1000) / 1000,
		Strain:     math.Round(weekTSS*monotony*10) / 10,
		Projection: ewmaProjection(days, 28),
	}
	if summary.ACWR > 0 {
		summary.ACWRStatus = getAcwrStatus(summary.ACWR)
	}
	if lastDay.CTL > 0 {
		summary.ACWRTrend = math.Round(lastDay.ATL/lastDay.CTL*100) / 100
	}
	return summary
}

func (h *Handler) GetPMC(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	from, to, ok := h.accountDates(w, r, userID)
	if !ok {
		return
	}
	splitBySport := r.URL.Query().Get("split_by_sport") == "true"

	if splitBySport {
		h.getPMCSplit(w, r, userID, from, to)
		return
	}

	days, err := h.DB.GetPMCRange(ctx, userID, from, to)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", publicerr.Text(err), r.URL.Path)
		return
	}

	if len(days) == 0 {
		httputil.WriteJSON(w, http.StatusOK, PMCResponse{})
		return
	}

	summary := summarizePMC(days)

	defaultFields := h.estimatedThresholds(ctx, userID)

	resp := PMCResponse{
		Days:                   days,
		ACWR:                   summary.ACWR,
		ACWRStatus:             summary.ACWRStatus,
		ACWRTrend:              summary.ACWRTrend,
		RampRate:               summary.RampRate,
		Monotony:               summary.Monotony,
		Strain:                 summary.Strain,
		Projection:             summary.Projection,
		UsingDefaultThresholds: len(defaultFields) > 0,
		DefaultThresholdFields: defaultFields,
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// estimatedThresholds only feeds a hint, so a failed read is logged and leaves
// it out.
func (h *Handler) estimatedThresholds(ctx context.Context, userID string) []string {
	fields, err := pmc.EstimatedThresholds(ctx, h.DB, userID)
	if err != nil {
		slog.Error("load estimated thresholds", "user_id", userID, "error", err)
	}
	return fields
}

// getPMCSplit handles the split_by_sport=true branch of GetPMC. It loads all
// sport_group rows, groups them by sport, and returns a PMCSplitResponse. The
// summary metrics (ACWR, RampRate, Monotony, Strain, Projection) are derived
// from the "__combined__" series, keeping them consistent with the default view.
func (h *Handler) getPMCSplit(w http.ResponseWriter, r *http.Request, userID string, from, to time.Time) {
	ctx := r.Context()

	allDays, err := h.DB.GetPMCRangeAllSports(ctx, userID, from, to)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", publicerr.Text(err), r.URL.Path)
		return
	}

	if len(allDays) == 0 {
		httputil.WriteJSON(w, http.StatusOK, PMCSplitResponse{
			Series: map[string][]model.PMCDay{},
		})
		return
	}

	// Group rows by sport_group. Empty sport_group means "__combined__" (legacy rows).
	series := make(map[string][]model.PMCDay)
	for _, d := range allDays {
		sg := d.SportGroup
		if sg == "" {
			sg = "__combined__"
		}
		series[sg] = append(series[sg], d)
	}

	// A sport-only range has no combined summary. Preserve its existing series.
	summary := summarizePMC(series["__combined__"])

	defaultFields := h.estimatedThresholds(ctx, userID)

	resp := PMCSplitResponse{
		Series:                 series,
		ACWR:                   summary.ACWR,
		ACWRStatus:             summary.ACWRStatus,
		ACWRTrend:              summary.ACWRTrend,
		RampRate:               summary.RampRate,
		Monotony:               summary.Monotony,
		Strain:                 summary.Strain,
		Projection:             summary.Projection,
		UsingDefaultThresholds: len(defaultFields) > 0,
		DefaultThresholdFields: defaultFields,
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// Year Progression
// ---------------------------------------------------------------------------

type YearProgressionYear struct {
	Year       int       `json:"year"`
	Monthly    []float64 `json:"monthly"`    // 12 values, index 0 = Jan
	Cumulative []float64 `json:"cumulative"` // 12 cumulative values
	Total      float64   `json:"total"`
}

type YearProgressionResponse struct {
	Metric   string                `json:"metric"`
	Years    []YearProgressionYear `json:"years"`
	BestYear int                   `json:"best_year"`
}

func (h *Handler) GetYearProgression(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "distance_m"
	}

	filter, ok := parseOutingFilter(w, r)
	if !ok {
		return
	}
	rows, err := h.DB.GetYearProgression(ctx, userID, metric, filter)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load year progression", err, "user_id", userID)
		return
	}

	// Pivot rows into per-year structs.
	yearMap := make(map[int]*YearProgressionYear)
	for _, row := range rows {
		y, ok := yearMap[row.Year]
		if !ok {
			y = &YearProgressionYear{
				Year:       row.Year,
				Monthly:    make([]float64, 12),
				Cumulative: make([]float64, 12),
			}
			yearMap[row.Year] = y
		}
		if row.Month >= 1 && row.Month <= 12 {
			y.Monthly[row.Month-1] = row.Value
		}
	}

	// Compute cumulative and total, find best year.
	var yearsList []YearProgressionYear
	bestYear := 0
	bestTotal := -1.0
	for _, y := range yearMap {
		var cum float64
		for i, v := range y.Monthly {
			cum += v
			y.Cumulative[i] = math.Round(cum*100) / 100
		}
		y.Total = math.Round(cum*100) / 100
		if y.Total > bestTotal {
			bestTotal = y.Total
			bestYear = y.Year
		}
		yearsList = append(yearsList, *y)
	}

	// Sort years ascending.
	for i := 1; i < len(yearsList); i++ {
		for j := i; j > 0 && yearsList[j].Year < yearsList[j-1].Year; j-- {
			yearsList[j], yearsList[j-1] = yearsList[j-1], yearsList[j]
		}
	}

	if yearsList == nil {
		yearsList = []YearProgressionYear{}
	}

	resp := YearProgressionResponse{
		Metric:   metric,
		Years:    yearsList,
		BestYear: bestYear,
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// Training Volume
// ---------------------------------------------------------------------------

// TrainingVolumePeriod is one period of the training volume. Total is not the
// sum of BySport, see database.TrainingVolumeRow.
type TrainingVolumePeriod struct {
	Period  string             `json:"period"`
	BySport map[string]float64 `json:"by_sport"`
	Total   float64            `json:"total"`
}

type TrainingVolumeResponse struct {
	Metric      string                 `json:"metric"`
	Granularity string                 `json:"granularity"`
	Periods     []TrainingVolumePeriod `json:"periods"`
}

func (h *Handler) GetTrainingVolume(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	granularity := r.URL.Query().Get("granularity")
	if granularity == "" {
		granularity = "week"
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "distance_m"
	}

	filter, ok := parseOutingFilter(w, r)
	if !ok {
		return
	}
	rows, err := h.DB.GetTrainingVolume(ctx, userID, granularity, metric, filter)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load training volume", err, "user_id", userID)
		return
	}

	periods := make([]TrainingVolumePeriod, 0, len(rows))
	for _, row := range rows {
		periods = append(periods, TrainingVolumePeriod{
			Period:  row.Period.Format(time.DateOnly),
			BySport: row.BySport,
			Total:   math.Round(row.Total*100) / 100,
		})
	}

	httputil.WriteJSON(w, http.StatusOK, TrainingVolumeResponse{
		Metric:      metric,
		Granularity: granularity,
		Periods:     periods,
	})
}

// GetRecentTraining returns the sums of today and the six days before it, per
// day and in total.
func (h *Handler) GetRecentTraining(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	recent, err := h.DB.GetRecentTraining(r.Context(), userID)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load recent training", err, "user_id", userID)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, recent)
}

// GetYearRidge returns the sums of every year up to today, in total, up to the
// present day of the year and per week, with the biggest outings of each week.
func (h *Handler) GetYearRidge(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ridge, err := h.DB.GetYearRidge(r.Context(), userID)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load the weeks of the years", err, "user_id", userID)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, ridge)
}

// ---------------------------------------------------------------------------
// Zone Distribution
// ---------------------------------------------------------------------------

type ZoneDistributionPeriod struct {
	Period string           `json:"period"`
	Zones  map[string]int64 `json:"zones"` // key = "zone_N", value = seconds
}

type ZoneDistributionResponse struct {
	ZoneType    string                   `json:"zone_type"`
	Granularity string                   `json:"granularity"`
	Periods     []ZoneDistributionPeriod `json:"periods"`
}

func (h *Handler) GetZoneDistribution(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	zoneType := r.URL.Query().Get("zone_type")
	if zoneType == "" {
		zoneType = "hr"
	}
	granularity := r.URL.Query().Get("granularity")
	if granularity == "" {
		granularity = "week"
	}

	filter, ok := parseOutingFilter(w, r)
	if !ok {
		return
	}
	rows, err := h.DB.GetZoneDistribution(ctx, userID, zoneType, granularity, filter)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load zone distribution", err, "user_id", userID)
		return
	}

	var periodOrder []string
	periodMap := make(map[string]map[string]int64)

	for _, row := range rows {
		key := row.Period.Format("2006-01-02")
		if _, ok := periodMap[key]; !ok {
			periodMap[key] = make(map[string]int64)
			periodOrder = append(periodOrder, key)
		}
		zoneKey := "zone_" + strconv.Itoa(row.ZoneIndex)
		periodMap[key][zoneKey] += row.TotalSeconds
	}

	periods := make([]ZoneDistributionPeriod, 0, len(periodOrder))
	for _, key := range periodOrder {
		periods = append(periods, ZoneDistributionPeriod{
			Period: key,
			Zones:  periodMap[key],
		})
	}

	httputil.WriteJSON(w, http.StatusOK, ZoneDistributionResponse{
		ZoneType:    zoneType,
		Granularity: granularity,
		Periods:     periods,
	})
}

// ---------------------------------------------------------------------------
// Personal Records
// ---------------------------------------------------------------------------

func (h *Handler) GetPersonalRecords(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	records, err := h.DB.GetPersonalRecords(ctx, userID)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load personal records", err, "user_id", userID)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"records": records,
	})
}

// ---------------------------------------------------------------------------
// Year Progression — Rolling Window
// ---------------------------------------------------------------------------

// YearProgressionRollingDataPoint is a single date + rolling-aggregate value.
type YearProgressionRollingDataPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// YearProgressionRollingYearGroup groups rolling data points by calendar year.
type YearProgressionRollingYearGroup struct {
	Year   int                               `json:"year"`
	Points []YearProgressionRollingDataPoint `json:"points"`
}

// YearProgressionRollingResponse is the response shape for /analytics/year-progression-rolling.
type YearProgressionRollingResponse struct {
	Metric      string                            `json:"metric"`
	PeriodDays  int                               `json:"period_days"`
	Granularity string                            `json:"granularity"`
	Years       []YearProgressionRollingYearGroup `json:"years"`
	BestYear    int                               `json:"best_year"`
}

func (h *Handler) GetYearProgressionRolling(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	q := r.URL.Query()

	metric := q.Get("metric")
	if metric == "" {
		metric = "distance_m"
	}
	switch metric {
	case "distance_m", "elevation_gain_m", "moving_time_s", "tss":
		// allowed
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "metric must be one of: distance_m, elevation_gain_m, moving_time_s, tss", r.URL.Path)
		return
	}

	periodDays := 30
	if v := q.Get("period_days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "period_days must be an integer between 1 and 365", r.URL.Path)
			return
		}
		periodDays = n
	}

	granularity := q.Get("granularity")
	if granularity == "" {
		granularity = "day"
	}
	switch granularity {
	case "day", "week":
		// allowed
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "granularity must be 'day' or 'week'", r.URL.Path)
		return
	}

	fromDate, toDate, dimensions, ok := h.rollingDates(w, r, userID)
	if !ok {
		return
	}
	filter := dimensions.outings()

	rows, err := h.DB.GetYearProgressionRolling(ctx, userID, metric, periodDays, granularity, filter, fromDate, toDate)
	if err != nil {
		writeAnalyticsReadError(w, r, "Internal Server Error", "failed to load rolling year progression", err, "user_id", userID)
		return
	}

	// Group rows by year; preserve all years present in the data.
	yearMap := make(map[int]*YearProgressionRollingYearGroup)
	var yearOrder []int
	for _, row := range rows {
		if _, exists := yearMap[row.Year]; !exists {
			yearMap[row.Year] = &YearProgressionRollingYearGroup{
				Year:   row.Year,
				Points: make([]YearProgressionRollingDataPoint, 0),
			}
			yearOrder = append(yearOrder, row.Year)
		}
		yearMap[row.Year].Points = append(yearMap[row.Year].Points, YearProgressionRollingDataPoint{
			Date:  row.Date.Format("2006-01-02"),
			Value: math.Round(row.Value*100) / 100,
		})
	}

	// Build ordered slice and find best year by max single-point value.
	years := make([]YearProgressionRollingYearGroup, 0, len(yearOrder))
	bestYear := 0
	bestPeak := -1.0
	for _, yr := range yearOrder {
		g := yearMap[yr]
		for _, pt := range g.Points {
			if pt.Value > bestPeak {
				bestPeak = pt.Value
				bestYear = yr
			}
		}
		years = append(years, *g)
	}

	resp := YearProgressionRollingResponse{
		Metric:      metric,
		PeriodDays:  periodDays,
		Granularity: granularity,
		Years:       years,
		BestYear:    bestYear,
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// rollingDates separates the chart span from an explicit limit on its inputs.
func (h *Handler) rollingDates(w http.ResponseWriter, r *http.Request, userID string) (time.Time, time.Time, AnalyticsFilter, bool) {
	dimensions := parseDimensions(r.URL.Query())
	fromDate, end := parseDateOnlyBounds(r)
	if !fromDate.IsZero() {
		// An explicit lower bound also limits the first window's input.
		dimensions.From = fromDate.Format(time.DateOnly)
	}
	if fromDate.IsZero() || end == nil {
		today, ok := h.accountToday(w, r, userID)
		if !ok {
			return time.Time{}, time.Time{}, AnalyticsFilter{}, false
		}
		if end == nil {
			end = &today
		}
		if fromDate.IsZero() {
			fromDate = time.Date(today.Year()-5, 1, 1, 0, 0, 0, 0, time.UTC)
		}
	}
	return fromDate, *end, dimensions, true
}
