package handler

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminconnect"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// The connection of an account to its own Garmin account. The key and the token
// are in no answer and no log entry.

// Machine error codes of the Garmin connection.
const (
	garminErrNotConnected     = "garmin_not_connected"
	garminErrAlreadyConnected = "garmin_already_connected"
	garminErrOutdated         = "garmin_selection_outdated"
	garminErrKeyRejected      = "garmin_key_rejected"
	garminErrKeyUnreadable    = "garmin_key_unreadable"
	garminErrOtherAccount     = "garmin_other_account"
	garminErrUnknownAccount   = "garmin_unknown_account"
	garminErrThrottled        = "garmin_throttled"
	garminErrUnavailable      = "garmin_unavailable"
)

const (
	garminBodyLimit      = 16 << 10
	garminSelectionLimit = 1 << 20 // about 80,000 activities

	garminDefaultDays = 30
	garminAll         = "all"
)

// garminIntervals are the minutes between two looks for new activities, 0 for
// never.
var garminIntervals = []int{0, 15, 60, 360, 1440}

type garminConnectionResponse struct {
	ID           string  `json:"id"`
	KeyExpiresOn *string `json:"key_expires_on"`
	// Since is a day or "all".
	Since              string     `json:"since"`
	EarlierSince       *string    `json:"earlier_since"` // applies once its selection is confirmed
	SelectionConfirmed bool       `json:"selection_confirmed"`
	IntervalMinutes    int        `json:"interval_minutes"`
	Paused             bool       `json:"paused"`
	ThrottledUntil     *time.Time `json:"throttled_until"`
	ConnectedAt        time.Time  `json:"connected_at"`
	// NextFetchAt is null if the next fetch waits for the account.
	NextFetchAt *time.Time `json:"next_fetch_at"`
	// FetchedAt is when activities were last fetched without a problem.
	FetchedAt     *time.Time `json:"fetched_at"`
	NewActivities int        `json:"new_activities"` // of the last fetches that had new ones
	// Problem is why the last fetch ended early, and null if it did not.
	Problem   *string               `json:"problem"`
	KeyNeeded bool                  `json:"key_needed"` // only another key helps
	Counts    *garminCountsResponse `json:"counts"`     // null before the first comparison
	// Health always has all kinds of health values, in the same order.
	Health []garminHealthResponse `json:"health"`
}

// garminHealthResponse is how far a kind of health values was fetched. Of one that
// is switched off it only says that.
type garminHealthResponse struct {
	Kind    database.GarminHealthKind `json:"kind"`
	Enabled bool                      `json:"enabled"`
	garminProgress
	// Parts are all curves of GarminCourses, which the rest sums up. Other kinds
	// have none.
	Parts []garminCurveResponse `json:"parts,omitempty"`
}

type garminCurveResponse struct {
	Kind database.GarminHealthKind `json:"kind"`
	garminProgress
}

type garminProgress struct {
	Complete   bool       `json:"complete"`     // the whole history was read
	Since      *string    `json:"since"`        // the first day with a value
	ReadBackTo *string    `json:"read_back_to"` // how far back the history was read
	Skipped    int        `json:"skipped"`      // days that could not be read or stored
	Problem    *string    `json:"problem"`
	RetryAt    *time.Time `json:"retry_at"` // null without a problem, or if only the account can try again
}

func newGarminHealth(c *database.GarminConnection) []garminHealthResponse {
	list := make([]garminHealthResponse, len(database.GarminHealthSwitches))
	for i, kind := range database.GarminHealthSwitches {
		if list[i].Kind = kind; kind != database.GarminCourses {
			list[i].Enabled, list[i].garminProgress = c.HealthOf(kind).Enabled, newGarminProgress(c, kind)
			continue
		}
		list[i].Enabled, list[i].garminProgress = c.HealthOf(database.GarminCurves[0]).Enabled, newGarminProgress(c, database.GarminCurves...)
		for _, curve := range database.GarminCurves {
			list[i].Parts = append(list[i].Parts, garminCurveResponse{curve, newGarminProgress(c, curve)})
		}
	}
	return list
}

// newGarminProgress sums up kinds with the same switch: the first day with a value
// of any, the day back to which those still to be read got, and the first problem.
func newGarminProgress(c *database.GarminConnection, kinds ...database.GarminHealthKind) garminProgress {
	sum := garminProgress{Complete: true}
	unread := slices.DeleteFunc(slices.Clone(kinds), func(kind database.GarminHealthKind) bool { return c.HealthOf(kind).Complete })
	if len(unread) == 0 {
		unread = kinds
	}
	back := c.HealthOf(unread[0]).ReadBackTo
	for _, kind := range unread[1:] {
		if h := c.HealthOf(kind); h.ReadBackTo == nil || back != nil && h.ReadBackTo.After(*back) {
			back = h.ReadBackTo
		}
	}
	var since *time.Time
	var skipped []time.Time
	for _, kind := range kinds {
		h := c.HealthOf(kind)
		if !h.Enabled {
			return garminProgress{}
		}
		sum.Complete = sum.Complete && h.Complete
		if h.FirstDay != nil && (since == nil || h.FirstDay.Before(*since)) {
			since = h.FirstDay
		}
		skipped = append(skipped, h.SkippedDays...)
		if problem, retry := c.HealthProblem(kind); problem != "" && sum.Problem == nil {
			sum.Problem, sum.RetryAt = &problem, retry
		}
	}
	slices.SortFunc(skipped, time.Time.Compare)
	sum.Skipped = len(slices.CompactFunc(skipped, time.Time.Equal))
	sum.Since, sum.ReadBackTo = formatGarminDay(since), formatGarminDay(back)
	return sum
}

func formatGarminDay(day *time.Time) *string {
	if day == nil {
		return nil
	}
	return new(day.Format(time.DateOnly))
}

// garminCountsResponse counts the activities in Garmin since the first day to
// import.
type garminCountsResponse struct {
	Present int `json:"present"`
	Missing int `json:"missing"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

func newGarminConnectionResponse(c *database.GarminConnection) garminConnectionResponse {
	response := garminConnectionResponse{
		ID: c.ID, Since: formatGarminSince(c.Since), SelectionConfirmed: c.Confirmed, IntervalMinutes: c.IntervalMinutes,
		Paused: c.Paused, ConnectedAt: c.ConnectedAt, FetchedAt: c.FetchedAt, NewActivities: c.NewActivities, KeyNeeded: c.NeedsKey(),
		NextFetchAt: c.NextFetch(), KeyExpiresOn: formatGarminDay(c.KeyExpiresOn), Health: newGarminHealth(c),
	}
	if c.Problem != "" {
		response.Problem = &c.Problem
	}
	if c.Counts != nil {
		response.Counts = new(garminCountsResponse(*c.Counts))
	}
	if c.EarlierSince != nil {
		response.EarlierSince = new(formatGarminSince(*c.EarlierSince))
	}
	if c.ThrottledUntil != nil && c.ThrottledUntil.After(time.Now()) {
		response.ThrottledUntil = c.ThrottledUntil
	}
	return response
}

func formatGarminSince(day time.Time) string {
	if day.IsZero() {
		return garminAll
	}
	return day.Format(time.DateOnly)
}

func parseGarminSince(value string) (time.Time, error) {
	if value == garminAll {
		return time.Time{}, nil
	}
	day, err := time.Parse(time.DateOnly, value)
	if err == nil && day.Year() < 1970 {
		err = errors.New("too early")
	}
	return day, err
}

func (h *Handler) garmin() garminconnect.Service {
	return garminconnect.Service{DB: h.DB, Garmin: h.GarminAPI, Secrets: h.secrets()}
}

type garminFailureResponse struct {
	GarminActivityID int64  `json:"garmin_activity_id"`
	StartDay         string `json:"start_day"`
	Reason           string `json:"reason"`
	Attempts         int    `json:"attempts"`
	// NextAttemptAt is null if the attempts are over.
	NextAttemptAt *time.Time `json:"next_attempt_at"`
}

func newGarminFailures(list []database.GarminFailure) []garminFailureResponse {
	failures := make([]garminFailureResponse, 0, len(list))
	for _, f := range list {
		failures = append(failures, garminFailureResponse{f.GarminID, f.StartDay.Format(time.DateOnly), f.Reason, f.Attempts, f.NextAttemptAt})
	}
	return failures
}

// GetGarminConnection answers {"connection": null} without one. The failures are
// the activities that could not be imported.
//
// GET /api/v1/import/garmin/connection
func (h *Handler) GetGarminConnection(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	c, err := h.DB.GetGarminConnection(r.Context(), userID)
	if errors.Is(err, database.ErrGarminNotConnected) {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"connection": nil})
		return
	}
	var failures []database.GarminFailure
	if err == nil {
		failures, err = h.DB.ListGarminFailures(r.Context(), userID, c.Since)
	}
	if err != nil {
		writeGarminError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"connection": newGarminConnectionResponse(c), "failures": newGarminFailures(failures)})
}

// afterGarminAction answers with the connection that an action of the account
// left behind, and starts the fetch that is due then.
func (h *Handler) afterGarminAction(w http.ResponseWriter, r *http.Request, userID string, c *database.GarminConnection, err error) {
	if err == nil {
		h.startDueGarminFetch(r.Context(), userID, c)
	}
	writeGarminConnection(w, r, http.StatusOK, c, err)
}

func writeGarminConnection(w http.ResponseWriter, r *http.Request, status int, c *database.GarminConnection, err error) {
	if err != nil {
		writeGarminError(w, r, err)
		return
	}
	httputil.WriteJSON(w, status, map[string]any{"connection": newGarminConnectionResponse(c)})
}

type garminKeyRequest struct {
	APIKey       string  `json:"api_key"`
	KeyExpiresOn *string `json:"key_expires_on"`
}

// read returns the key without spaces around it and the day on which it
// expires, nil if unknown.
func (req garminKeyRequest) read(w http.ResponseWriter) (key string, expires *time.Time, ok bool) {
	if key = strings.TrimSpace(req.APIKey); key == "" {
		writeInvalidGarminRequest(w, "api_key is required")
		return "", nil, false
	}
	expires, ok = parseGarminExpiry(w, req.KeyExpiresOn)
	return key, expires, ok
}

// parseGarminExpiry returns the day on which a key expires, nil if unknown.
func parseGarminExpiry(w http.ResponseWriter, value *string) (*time.Time, bool) {
	if value == nil {
		return nil, true
	}
	day, err := time.Parse(time.DateOnly, *value)
	if err != nil {
		writeInvalidGarminRequest(w, "key_expires_on must be null or a day like 2026-05-01")
		return nil, false
	}
	return &day, true
}

// ConnectGarmin checks a key with Garmin and stores it. Without since,
// activities of the last 30 days are to be imported. health switches all kinds of
// health values on, and their fetch starts at once.
//
// POST /api/v1/import/garmin/connection
func (h *Handler) ConnectGarmin(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		garminKeyRequest
		Since  *string `json:"since"`
		Health bool    `json:"health"`
	}
	if !decodeJSONObjectBody(w, r, &req, garminBodyLimit, false) {
		return
	}
	key, expires, ok := req.read(w)
	if !ok {
		return
	}
	since, err := h.defaultGarminSince(r.Context(), userID)
	if err != nil {
		writeGarminError(w, r, err)
		return
	}
	if req.Since != nil {
		if since, err = parseGarminSince(*req.Since); err != nil {
			writeInvalidGarminSince(w)
			return
		}
	}
	if !h.requireEncryptionKey(w, r) {
		return
	}
	if err := h.garmin().Connect(r.Context(), userID, key, expires, since, req.Health); err != nil {
		writeGarminError(w, r, err)
		return
	}
	c, err := h.DB.GetGarminConnection(r.Context(), userID)
	if err == nil {
		h.startDueGarminFetch(r.Context(), userID, c)
	}
	writeGarminConnection(w, r, http.StatusCreated, c, err)
}

func (h *Handler) defaultGarminSince(ctx context.Context, userID string) (time.Time, error) {
	name, err := h.DB.AccountTimeZone(ctx, userID)
	if err != nil {
		return time.Time{}, err
	}
	_, zone := timezone.Resolve(name)
	year, month, day := time.Now().In(zone).Date()
	return time.Date(year, month, day-garminDefaultDays, 0, 0, 0, 0, time.UTC), nil
}

// ReplaceGarminKey stores another key of the same Garmin account.
//
// PUT /api/v1/import/garmin/connection/key
func (h *Handler) ReplaceGarminKey(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req garminKeyRequest
	if !decodeJSONObjectBody(w, r, &req, garminBodyLimit, false) {
		return
	}
	key, expires, ok := req.read(w)
	if !ok || !h.requireEncryptionKey(w, r) {
		return
	}
	c, err := h.garmin().ReplaceKey(r.Context(), userID, key, expires)
	h.afterGarminAction(w, r, userID, c, err)
}

// PatchGarminConnection changes settings. An earlier since waits for its
// selection once the first one was confirmed, a later one applies at once. health
// names the kinds of health values to switch. The values of one that is switched
// off stay. Switched on again, its whole history is read anew.
//
// PATCH /api/v1/import/garmin/connection
func (h *Handler) PatchGarminConnection(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		Since           *string                            `json:"since"`
		IntervalMinutes *int                               `json:"interval_minutes"`
		Paused          *bool                              `json:"paused"`
		KeyExpiresOn    model.Optional[string]             `json:"key_expires_on"`
		Health          map[database.GarminHealthKind]bool `json:"health"`
	}
	if !decodeJSONObjectBody(w, r, &req, garminBodyLimit, false) {
		return
	}
	var since time.Time
	var err error
	if req.Since != nil {
		if since, err = parseGarminSince(*req.Since); err != nil {
			writeInvalidGarminSince(w)
			return
		}
	}
	expires, ok := parseGarminExpiry(w, req.KeyExpiresOn.Value)
	if !ok {
		return
	}
	if req.IntervalMinutes != nil && !slices.Contains(garminIntervals, *req.IntervalMinutes) {
		writeInvalidGarminRequest(w, "interval_minutes must be 0, 15, 60, 360 or 1440")
		return
	}
	for kind := range req.Health {
		if !slices.Contains(database.GarminHealthSwitches, kind) {
			writeInvalidGarminRequest(w, "health names an unknown kind")
			return
		}
	}
	c, err := h.DB.UpdateGarminConnection(r.Context(), userID, func(c *database.GarminConnection) error {
		if req.Since != nil {
			c.ChangeSince(since)
		}
		if req.IntervalMinutes != nil {
			c.IntervalMinutes = *req.IntervalMinutes
		}
		if req.Paused != nil {
			c.Paused = *req.Paused
		}
		if req.KeyExpiresOn.Set {
			c.KeyExpiresOn = expires
		}
		for kind, on := range req.Health {
			c.SwitchHealth(kind, on)
		}
		return nil
	})
	h.afterGarminAction(w, r, userID, c, err)
}

// DisconnectGarmin forgets the key and the settings. Activities stay, and
// deleted ones stay remembered.
//
// DELETE /api/v1/import/garmin/connection
func (h *Handler) DisconnectGarmin(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if err := h.DB.DeleteGarminConnection(r.Context(), userID); err != nil {
		writeGarminError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type garminComparisonResponse struct {
	Connection garminConnectionResponse `json:"connection"`
	// Since belongs to the lists and has to be sent with the selection.
	Since   string                `json:"since"`
	Present int                   `json:"present"`
	Missing []garminEntryResponse `json:"missing"`
	Failed  []garminEntryResponse `json:"failed"`  // could not be imported
	Skipped []garminEntryResponse `json:"skipped"` // deleted or left out
}

type garminEntryResponse struct {
	GarminActivityID int64   `json:"garmin_activity_id"`
	Name             string  `json:"name"`
	SportType        *string `json:"sport_type"`
	SubType          *string `json:"sub_type"`
	// StartedAtLocal is the local time without a zone.
	StartedAtLocal string   `json:"started_at_local"`
	ElapsedTimeS   *int64   `json:"elapsed_time_s"`
	DistanceM      *float64 `json:"distance_m"`
}

func newGarminEntries(list []garminapi.Activity) []garminEntryResponse {
	entries := make([]garminEntryResponse, 0, len(list))
	for _, a := range list {
		entry := garminEntryResponse{
			GarminActivityID: *a.ActivityID, Name: a.ActivityName,
			StartedAtLocal: strings.Replace(a.StartTimeLocal, " ", "T", 1), DistanceM: a.Distance,
		}
		if a.ElapsedDuration != nil {
			entry.ElapsedTimeS = new(int64(math.Round(*a.ElapsedDuration)))
		}
		if a.ActivityType != nil {
			if listed, ok := garmin.ListedSport(a.ActivityType.TypeKey); ok {
				entry.SportType = &listed.Sport
				if listed.HasSubType() {
					entry.SubType = &listed.SubType
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

// CompareGarmin reads the list of activities from Garmin and answers with those
// the account does not have. If there are none, the selection is confirmed. If
// Garmin had rejected the key before, the next fetch is due.
//
// POST /api/v1/import/garmin/connection/compare
func (h *Handler) CompareGarmin(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	found, err := h.garmin().Compare(r.Context(), userID)
	if err != nil {
		writeGarminError(w, r, err)
		return
	}
	h.startDueGarminFetch(r.Context(), userID, found.Connection)
	httputil.WriteJSON(w, http.StatusOK, garminComparisonResponse{
		Connection: newGarminConnectionResponse(found.Connection), Since: formatGarminSince(found.Since), Present: found.Present,
		Missing: newGarminEntries(found.Missing), Failed: newGarminEntries(found.Failed), Skipped: newGarminEntries(found.Skipped),
	})
}

// SelectGarminActivities confirms the selection of a comparison. Entries that it
// does not name keep their state.
//
// POST /api/v1/import/garmin/connection/selection
func (h *Handler) SelectGarminActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		ConnectionID string `json:"connection_id"`
		Since        string `json:"since"`
		// Skip are entries to leave out, Load skipped or failed ones to import.
		Skip []int64 `json:"skip"`
		Load []int64 `json:"load"`
	}
	if !decodeJSONObjectBody(w, r, &req, garminSelectionLimit, false) {
		return
	}
	since, err := parseGarminSince(req.Since)
	if err != nil {
		writeInvalidGarminSince(w)
		return
	}
	named := slices.Concat(req.Skip, req.Load)
	slices.Sort(named)
	if len(named) > 0 && named[0] <= 0 || len(slices.Compact(named)) != len(req.Skip)+len(req.Load) {
		writeInvalidGarminRequest(w, "skip and load must name every activity once")
		return
	}
	c, err := h.DB.ConfirmGarminSelection(r.Context(), userID, req.ConnectionID, since, req.Skip, req.Load)
	h.afterGarminAction(w, r, userID, c, err)
}

func writeInvalidGarminRequest(w http.ResponseWriter, message string) {
	httputil.WriteMachineError(w, http.StatusBadRequest, jsonBodyErrInvalidRequest, message, nil)
}

func writeInvalidGarminSince(w http.ResponseWriter) {
	writeInvalidGarminRequest(w, `since must be "all" or a day like 2026-05-01`)
}

var garminErrors = []struct {
	err     error
	status  int
	code    string
	message string
}{
	{database.ErrGarminNotConnected, http.StatusNotFound, garminErrNotConnected, "no Garmin account is connected"},
	{database.ErrGarminConnected, http.StatusConflict, garminErrAlreadyConnected, "a Garmin account is already connected"},
	{database.ErrGarminOutdated, http.StatusConflict, garminErrOutdated, "the connection has changed, compare again"},
	{garminconnect.ErrOtherAccount, http.StatusConflict, garminErrOtherAccount, "the key belongs to another Garmin account, disconnect first"},
	{garminconnect.ErrUnknownAccount, http.StatusConflict, garminErrUnknownAccount, "the Garmin account of the key has no activity to tell it by, disconnect first"},
	{garminconnect.ErrUnreadableKey, http.StatusConflict, garminErrKeyUnreadable, "the stored key cannot be decrypted, enter it again"},
	{garminapi.ErrRejected, http.StatusUnprocessableEntity, garminErrKeyRejected, "Garmin rejected the key"},
	{garminapi.ErrForbidden, http.StatusUnprocessableEntity, garminErrKeyRejected, "Garmin rejected the key"},
}

func writeGarminError(w http.ResponseWriter, r *http.Request, err error) {
	if middleware.ClientGone(r, err) {
		return // no one waits for the answer
	}
	if wait, ok := errors.AsType[*garminconnect.WaitError](err); ok {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(time.Until(wait.Until).Seconds())))))
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, garminErrThrottled, "Garmin asked for fewer requests",
			map[string]any{"retry_at": wait.Until.UTC().Format(time.RFC3339)})
		return
	}
	for _, known := range garminErrors {
		if errors.Is(err, known.err) {
			if known.code == garminErrKeyUnreadable {
				slog.Error("decrypt Garmin key", "error", err)
			}
			httputil.WriteMachineError(w, known.status, known.code, known.message, nil)
			return
		}
	}
	switch {
	case errors.Is(err, secretstore.ErrNoKey):
		writeMissingEncryptionKey(w, r)
	case garminapi.IsUnavailable(err):
		slog.Warn("Garmin did not answer", "error", err)
		httputil.WriteMachineError(w, http.StatusBadGateway, garminErrUnavailable, "Garmin does not answer as expected, try again later", nil)
	default:
		slog.Error("Garmin connection", "path", r.URL.Path, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "the Garmin connection could not be read or changed", r.URL.Path)
	}
}
