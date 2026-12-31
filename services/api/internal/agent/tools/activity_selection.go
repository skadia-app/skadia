package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const (
	defaultActivitySelectionDays = 30
	defaultActivityTrendDays     = 365
	defaultActivitySampleLimit   = 10
	maxActivitySampleLimit       = 50
	maxBulkTagActivityIDs        = 5000
	// maxShownActivityIDs limits the IDs shown on cards and in criteria.
	maxShownActivityIDs = 5
)

// Both bulk writes that name their recordings themselves accept these filters.
const activitySelectionFilters = `"sport_type": {"type": "string"},
    "sub_type": {"type": "string"},
    "days": {"type": "integer", "minimum": 1},
    "date_from": {"type": "string", "format": "date"},
    "date_to": {"type": "string", "format": "date"},
    "min_distance_km": {"type": "number", "minimum": 0},
    "max_distance_km": {"type": "number", "minimum": 0},
    "title_search": {"type": "string", "description": "Own titles only"},
    "gear_id": {"type": "string", "format": "uuid"},
    "tag_name": {"type": "string"},
    "is_electric": {"type": "boolean"},
    "is_indoor": {"type": "boolean"},
    "is_virtual": {"type": "boolean"},
    "is_commute": {"type": "boolean"}`

const bulkActivitySelectionSchema = `{
      "type": "object",
      "properties": {
        "activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "maxItems": 5000},
        "sport_query": {"type": "string"},
        ` + activitySelectionFilters + `,
        "all_history": {"type": "boolean"}
      },
      "additionalProperties": false
    }`

// Property descriptions are left out: they would cost a model with a small
// context the room for the result.
var previewActivitySelectionInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "minItems": 1, "maxItems": 5000},
    "sport_query": {"type": "string"},
    "sport_type": {"type": "string"},
    "sub_type": {"type": "string"},
    "days": {"type": "integer", "minimum": 1},
    "date_from": {"type": "string", "format": "date"},
    "date_to": {"type": "string", "format": "date"},
    "min_distance_km": {"type": "number", "minimum": 0},
    "max_distance_km": {"type": "number", "minimum": 0},
    "title_search": {"type": "string"},
    "gear_id": {"type": "string", "format": "uuid"},
    "tag_name": {"type": "string"},
    "is_electric": {"type": "boolean"},
    "is_indoor": {"type": "boolean"},
    "is_virtual": {"type": "boolean"},
    "is_commute": {"type": "boolean"},
    "country_codes": {"type": "array", "items": {"type": "string", "pattern": "^[A-Za-z]{2}$"}, "minItems": 1},
    "all_history": {"type": "boolean"},
    "sample_size": {"type": "integer", "minimum": 1, "maximum": 50}
  },
  "additionalProperties": false
}`)

type activitySelectionCriteria struct {
	ActivityIDs       []string `json:"activity_ids,omitempty"`
	SportQuery        string   `json:"sport_query,omitempty"`
	SportType         string   `json:"sport_type,omitempty"`
	SubType           *string  `json:"sub_type,omitempty"`
	Days              *int     `json:"days,omitempty"`
	DateFrom          string   `json:"date_from,omitempty"`
	DateTo            string   `json:"date_to,omitempty"`
	MinDistanceKM     *float64 `json:"min_distance_km,omitempty"`
	MaxDistanceKM     *float64 `json:"max_distance_km,omitempty"`
	TitleSearch       string   `json:"title_search,omitempty"`
	GearID            string   `json:"gear_id,omitempty"`
	TagName           string   `json:"tag_name,omitempty"`
	IsElectric        *bool    `json:"is_electric,omitempty"`
	IsIndoor          *bool    `json:"is_indoor,omitempty"`
	IsVirtual         *bool    `json:"is_virtual,omitempty"`
	IsCommute         *bool    `json:"is_commute,omitempty"`
	CountryCodes      []string `json:"country_codes,omitempty"`
	AllHistory        bool     `json:"all_history,omitempty"`
	dates             activityDates
	gear              uuid.UUID
	statisticsRead    bool
	matchEmptySubtype bool
}

type previewActivitySelectionArgs struct {
	activitySelectionCriteria
	SampleSize *int `json:"sample_size,omitempty"`
}

type activitySelectionPlan struct {
	CriteriaForResponse map[string]any
	Conditions          []string
	Params              []any
	// OwnTag is the condition that the activity itself has the tag of the criteria,
	// empty without one.
	OwnTag       string
	TitlePattern string
}

type activitySelectionResult struct {
	Count      int
	IDs        []string
	Sample     []map[string]any
	Truncated  bool
	Cap        int
	SampleSize int
	Criteria   map[string]any
}

func PreviewActivitySelectionTool() *Tool {
	return &Tool{
		Name:           "preview_activity_selection",
		Description:    "Preview an activity selection for a change.",
		InputSchema:    previewActivitySelectionInputSchema,
		Permission:     PermissionRead,
		AuditMode:      AuditPreview,
		IsUserOwned:    true,
		ExecutePreview: executePreviewActivitySelection,
	}
}

func executePreviewActivitySelection(ctx context.Context, deps *PreviewExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	args, err := decodePreviewSelection(raw)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.Readonly == nil {
		return nil, agent.ReaderUnavailableError{}
	}
	today := deps.today
	if today == nil {
		today = func() (time.Time, error) { return statisticsToday(ctx, nil, userID) }
	}
	selection, err := prepareActivitySelection(args.activitySelectionCriteria, today)
	if err != nil {
		return nil, err
	}
	sampleSize := defaultActivitySampleLimit
	if args.SampleSize != nil {
		sampleSize = min(max(*args.SampleSize, 1), maxActivitySampleLimit)
	}
	preview := selectionPreview{selection: selection, sampleLimit: sampleSize}
	// Count, IDs, calendar and samples come from one snapshot.
	err = withStatistics(ctx, &Deps{Readonly: deps.Readonly}, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		if preview.found, err = selection.read(ctx, tx, userID, cal); err != nil {
			return err
		}
		preview.samples, err = selection.samples(ctx, tx, userID, cal, sampleStrings(preview.found.IDs, sampleSize))
		return err
	})
	if err != nil {
		return nil, err
	}
	return preview.response(), nil
}

func decodePreviewSelection(raw json.RawMessage) (previewActivitySelectionArgs, error) {
	var args previewActivitySelectionArgs
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := decodeAggregate(raw, &args); err != nil {
		return args, fmt.Errorf("decode preview_activity_selection args: %w", err)
	}
	return args, nil
}

// activitySelection is a checked selection of single recordings whose days are
// fixed. A preview and the change that refers to it read the same one.
type activitySelection struct {
	activityWindow
	// explicit says that the request itself named recordings, a criterion or
	// the whole history, before any default period. Only then may it be changed.
	explicit bool
}

func prepareActivitySelection(criteria activitySelectionCriteria, today func() (time.Time, error)) (activitySelection, error) {
	c, err := normalizeSelectionInput(criteria)
	if err != nil {
		return activitySelection{}, err
	}
	if c, err = normalizeActivityFilters(c); err != nil {
		return activitySelection{}, err
	}
	w, err := prepareWindow(c, defaultActivitySelectionDays, today)
	if err != nil {
		return activitySelection{}, err
	}
	w.filters.matchEmptySubtype = true
	return activitySelection{w, hasExplicitActivitySelection(c)}, nil
}

// selectedRecordings are all matches, newest first. IDs ends at the first one
// over the limit of a change, Count does not.
type selectedRecordings struct {
	Count int
	IDs   []string
}

func (s activitySelection) read(ctx context.Context, tx pgx.Tx, userID string, cal database.OutingCalendar) (selectedRecordings, error) {
	var found selectedRecordings
	if named := s.filters.ActivityIDs; len(named) > 0 {
		var available int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM activities a WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, named).Scan(&available); err != nil {
			return found, fmt.Errorf("check activity availability: %w", err)
		}
		if available < len(named) {
			return found, agent.ToolInputError("activity_ids contains an unknown or unavailable activity")
		}
	}
	plan := s.plan(userID)
	from := "activities a"
	if s.dates != (calendar.Range{}) {
		from += cal.RecordingDaySQL(&plan.Params)
	}
	rows, err := tx.Query(ctx, "SELECT a.id::text, COUNT(*) OVER () FROM "+from+" WHERE "+strings.Join(plan.Conditions, " AND ")+
		fmt.Sprintf(" ORDER BY a.started_at DESC NULLS LAST, a.id LIMIT %d", maxBulkTagActivityIDs+1), plan.Params...)
	if err != nil {
		return found, fmt.Errorf("resolve activity selection: %w", err)
	}
	var id string
	if _, err = pgx.ForEachRow(rows, []any{&id, &found.Count}, func() error {
		found.IDs = append(found.IDs, id)
		return nil
	}); err != nil {
		return found, fmt.Errorf("resolve activity selection: %w", err)
	}
	if found.Count < len(s.filters.ActivityIDs) {
		return found, agent.ToolInputError("activity_ids contains an activity excluded by the selection filters")
	}
	return found, nil
}

func (s activitySelection) plan(userID string) *activitySelectionPlan {
	conditions, params := []string{"a.user_id = $1"}, []any{userID}
	if len(s.filters.ActivityIDs) > 0 {
		params = append(params, s.filters.ActivityIDs)
		conditions = append(conditions, fmt.Sprintf("a.id = ANY($%d::uuid[])", len(params)))
	}
	conditions, params = s.dayConditions(conditions, params)
	return recordingFilters(s.filters, ownRecording, conditions, params)
}

// samples reads the details of the first matches.
func (s activitySelection) samples(ctx context.Context, tx pgx.Tx, userID string, cal database.OutingCalendar, ids []string) ([]map[string]any, error) {
	if len(ids) == 0 {
		return []map[string]any{}, nil
	}
	params, pattern := []any{userID, ids}, ""
	if title := s.filters.TitleSearch; title != "" {
		params, pattern = append(params, "%"+database.EscapeLike(title)+"%"), "$3"
	}
	rows, err := statisticsRows(ctx, tx, "SELECT "+activityRowColumns(pattern, "")+", a.sport_type, a.sub_type, a.started_at, local_day, "+
		activityMeasures+", a.elapsed_time_s, a.avg_heart_rate, "+
		"a.avg_speed_ms, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute "+
		"FROM activities a "+activityNetJoin+cal.RecordingDayJoinSQL(&params)+
		" WHERE a.user_id = $1 AND a.id = ANY($2::uuid[]) ORDER BY a.started_at DESC NULLS LAST, a.id", params)
	if err != nil {
		return nil, fmt.Errorf("sample activity selection: %w", err)
	}
	samples := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		samples = append(samples, formatRecording(row))
	}
	return samples, nil
}

type selectionPreview struct {
	selection   activitySelection
	found       selectedRecordings
	samples     []map[string]any
	sampleLimit int
}

// response keeps what a change needs under storedSelectionKey. It never leaves
// the audit entry (see publicSelectionPreview).
func (p selectionPreview) response() map[string]any {
	stored := p.selection.stored(p.found)
	return p.selection.withWindowCriteria(map[string]any{
		"count":             p.found.Count,
		"executable":        stored.Executable,
		"sample_count":      len(p.samples),
		"sample_activities": p.samples,
		"cap":               map[string]any{"sample_limit": p.sampleLimit, "write_limit": maxBulkTagActivityIDs},
		"truncated":         p.found.Count > len(p.samples),
		storedSelectionKey:  stored,
	})
}

func resolveActivitySelectionIDs(ctx context.Context, pool *pgxpool.Pool, userID string, criteria activitySelectionCriteria, now time.Time, cap int) (*activitySelectionResult, error) {
	normalized, err := normalizeExplicitActivitySelection(criteria, cap)
	if err != nil {
		return nil, err
	}
	return resolveNormalizedActivitySelectionIDs(ctx, pool, userID, normalized, now, cap)
}

func resolveNormalizedActivitySelectionIDs(ctx context.Context, pool *pgxpool.Pool, userID string, normalized activitySelectionCriteria, now time.Time, cap int) (*activitySelectionResult, error) {
	var result *activitySelectionResult
	if err := withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		var err error
		result, err = resolveActivitySelectionIDsTx(ctx, tx, userID, normalized, now, cap)
		return err
	}); err != nil {
		return nil, err
	}
	return result, nil
}

// resolveActivitySelectionIDsTx resolves normalized explicit criteria inside
// the caller's repeatable-read transaction so follow-up queries can inspect the
// same snapshot without re-running the selection.
func resolveActivitySelectionIDsTx(ctx context.Context, tx pgx.Tx, userID string, normalized activitySelectionCriteria, now time.Time, cap int) (*activitySelectionResult, error) {
	plan := buildActivitySelectionPlanFromNormalized(userID, normalized, now, ownRecording)
	countSQL := "SELECT COUNT(*) FROM activities a WHERE " + strings.Join(plan.Conditions, " AND ")
	idSQL := "SELECT a.id::text FROM activities a WHERE " + strings.Join(plan.Conditions, " AND ") +
		fmt.Sprintf(" ORDER BY a.started_at DESC NULLS LAST, a.id LIMIT %d", cap+1)
	if len(normalized.ActivityIDs) > 0 {
		var availableCount int
		if err := tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM activities a WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`,
			userID, normalized.ActivityIDs,
		).Scan(&availableCount); err != nil {
			return nil, fmt.Errorf("check activity availability: %w", err)
		}
		if availableCount < len(normalized.ActivityIDs) {
			return nil, agent.ToolInputError("activity_ids contains an unknown or unavailable activity")
		}
	}
	var count int
	if err := tx.QueryRow(ctx, countSQL, plan.Params...).Scan(&count); err != nil {
		return nil, fmt.Errorf("count activity selection: %w", err)
	}
	if len(normalized.ActivityIDs) > 0 && count < len(normalized.ActivityIDs) {
		return nil, agent.ToolInputError("activity_ids contains an activity excluded by the selection filters")
	}
	if count == 0 {
		return nil, agent.ToolInputError("selection matched no activities")
	}
	if cap > 0 && count > cap {
		return nil, agent.ToolInputError(fmt.Sprintf("selection matches more than %d activities; narrow the filters", cap))
	}
	rows, err := tx.Query(ctx, idSQL, plan.Params...)
	if err != nil {
		return nil, fmt.Errorf("resolve activity selection: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0, min(count, cap))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity selection id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &activitySelectionResult{
		Count:     count,
		IDs:       ids,
		Truncated: false,
		Cap:       cap,
		Criteria:  plan.CriteriaForResponse,
	}, nil
}

// parseStrictUUID accepts only a 36-character hyphenated UUID (case-insensitive,
// surrounding whitespace trimmed) and returns its parsed value and lowercase
// canonical representation.
func parseStrictUUID(raw string) (uuid.UUID, string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 36 {
		return uuid.Nil, "", false
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil || !strings.EqualFold(trimmed, parsed.String()) {
		return uuid.Nil, "", false
	}
	return parsed, parsed.String(), true
}

func normalizeStrictActivityIDs(rawIDs []string, cap int) ([]string, error) {
	if len(rawIDs) == 0 {
		return nil, agent.ToolInputError("activity_ids must not be empty")
	}
	if cap > 0 && len(rawIDs) > cap {
		return nil, agent.ToolInputError(fmt.Sprintf("activity_ids must contain at most %d entries", cap))
	}
	out := make([]string, 0, len(rawIDs))
	seen := make(map[string]bool, len(rawIDs))
	for _, raw := range rawIDs {
		_, canonical, ok := parseStrictUUID(raw)
		if !ok {
			return nil, agent.ToolInputError("activity_ids must contain UUIDs")
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out, nil
}

// normalizeSelectionInput checks what a selection of single recordings demands
// beyond the filters of the statistics, before anything is cleaned away.
func normalizeSelectionInput(criteria activitySelectionCriteria) (activitySelectionCriteria, error) {
	if criteria.SubType != nil {
		trimmed := strings.TrimSpace(*criteria.SubType)
		if trimmed == "" && *criteria.SubType != "" {
			return criteria, agent.ToolInputError("sub_type must not be blank; use an empty string for activities without a subtype")
		}
		criteria.SubType = &trimmed
	}
	if criteria.ActivityIDs != nil {
		ids, err := normalizeStrictActivityIDs(criteria.ActivityIDs, maxBulkTagActivityIDs)
		if err != nil {
			return criteria, err
		}
		criteria.ActivityIDs = ids
	}
	if strings.TrimSpace(criteria.GearID) != "" {
		_, gear, ok := parseStrictUUID(criteria.GearID)
		if !ok {
			return criteria, agent.ToolInputError("gear_id must be a UUID")
		}
		criteria.GearID = gear
	}
	if criteria.CountryCodes != nil {
		if len(criteria.CountryCodes) == 0 {
			return criteria, agent.ToolInputError("country_codes must not be empty")
		}
		if slices.ContainsFunc(criteria.CountryCodes, func(code string) bool { return !twoLetters.MatchString(code) }) {
			return criteria, agent.ToolInputError("country_codes must contain two-letter codes")
		}
		criteria.CountryCodes = normalizeAgentCountryCodes(criteria.CountryCodes)
		slices.Sort(criteria.CountryCodes)
	}
	return criteria, nil
}

var twoLetters = regexp.MustCompile(`^[A-Za-z]{2}$`)

// normalizeExplicitActivitySelection validates selection criteria for bulk
// write tools before any default period is applied.
func normalizeExplicitActivitySelection(criteria activitySelectionCriteria, cap int) (activitySelectionCriteria, error) {
	if criteria.SubType != nil {
		trimmed := strings.TrimSpace(*criteria.SubType)
		if trimmed == "" && *criteria.SubType != "" {
			return criteria, agent.ToolInputError("sub_type must not be blank; use an empty string for activities without a subtype")
		}
		criteria.SubType = &trimmed
	}
	if criteria.ActivityIDs != nil {
		strictIDs, err := normalizeStrictActivityIDs(criteria.ActivityIDs, cap)
		if err != nil {
			return criteria, err
		}
		criteria.ActivityIDs = strictIDs
	}
	if strings.TrimSpace(criteria.GearID) != "" {
		_, canonicalGearID, ok := parseStrictUUID(criteria.GearID)
		if !ok {
			return criteria, agent.ToolInputError("gear_id must be a UUID")
		}
		criteria.GearID = canonicalGearID
	}
	normalized, err := normalizeActivitySelectionCriteria(criteria)
	if err != nil {
		return normalized, err
	}
	if !hasExplicitActivitySelection(normalized) {
		return normalized, agent.ToolInputError("selection requires a filter, activity_ids, or all_history: true")
	}
	normalized.matchEmptySubtype = true
	return normalized, nil
}

func hasExplicitActivitySelection(criteria activitySelectionCriteria) bool {
	return len(criteria.ActivityIDs) > 0 ||
		criteria.AllHistory ||
		criteria.SportQuery != "" ||
		criteria.SportType != "" ||
		criteria.SubType != nil ||
		criteria.Days != nil ||
		criteria.DateFrom != "" ||
		criteria.DateTo != "" ||
		criteria.MinDistanceKM != nil ||
		criteria.MaxDistanceKM != nil ||
		criteria.TitleSearch != "" ||
		criteria.GearID != "" ||
		criteria.TagName != "" ||
		criteria.IsElectric != nil ||
		criteria.IsIndoor != nil ||
		criteria.IsVirtual != nil ||
		criteria.IsCommute != nil ||
		len(criteria.CountryCodes) > 0
}

// recordingScope sets the reach of both title and tag criteria.
type recordingScope int

const (
	// ownRecording matches only a recording’s own titles and tags. Write tools use
	// it, also in their previews: they change exactly these rows.
	ownRecording recordingScope = iota
	// wholeOuting also matches titles and tags on a leg or another device of
	// its recording group, as the statistics do.
	wholeOuting
)

// buildActivitySelectionPlan selects the activities a search finds: every
// visible one, also those left out of the statistics, a multisport activity and
// each of its legs on their own. For sums see activityOutingFilter, for the
// recordings of a change activitySelection.
func buildActivitySelectionPlan(userID string, criteria activitySelectionCriteria, now time.Time, scope recordingScope) (*activitySelectionPlan, error) {
	normalized, err := normalizeActivitySelectionCriteria(criteria)
	if err != nil {
		return nil, err
	}
	return buildActivitySelectionPlanFromNormalized(userID, normalized, now, scope), nil
}

func buildActivitySelectionPlanFromNormalized(userID string, normalized activitySelectionCriteria, now time.Time, scope recordingScope) *activitySelectionPlan {
	conditions := []string{"a.user_id = $1"}
	params := []any{userID}

	if len(normalized.ActivityIDs) > 0 {
		params = append(params, normalized.ActivityIDs)
		conditions = append(conditions, fmt.Sprintf("a.id::text = ANY($%d)", len(params)))
	}
	period, defaultDaysApplied := resolveActivityPeriod(&normalized, now, defaultActivitySelectionDays)
	for _, bound := range period {
		params = append(params, bound.at)
		conditions = append(conditions, fmt.Sprintf("a.started_at %s $%d", bound.operator, len(params)))
	}

	plan := recordingFilters(normalized, scope, conditions, params)
	plan.CriteriaForResponse = activitySelectionCriteriaResponse(normalized, defaultDaysApplied)
	return plan
}

func recordingFilters(normalized activitySelectionCriteria, scope recordingScope, conditions []string, params []any) *activitySelectionPlan {
	conditions, params = applyActivityFilters(conditions, params, ActivityFilters{
		TableAlias:        "a",
		SportType:         normalized.SportType,
		SubType:           normalized.SubType,
		matchEmptySubtype: normalized.statisticsRead || normalized.matchEmptySubtype,
		IsElectric:        normalized.IsElectric,
		IsIndoor:          normalized.IsIndoor,
		IsVirtual:         normalized.IsVirtual,
		IsCommute:         normalized.IsCommute,
		CountryCodes:      normalized.CountryCodes,
	})
	if normalized.MinDistanceKM != nil {
		params = append(params, *normalized.MinDistanceKM*1000)
		conditions = append(conditions, fmt.Sprintf("a.distance_m >= $%d", len(params)))
	}
	if normalized.MaxDistanceKM != nil {
		params = append(params, *normalized.MaxDistanceKM*1000)
		conditions = append(conditions, fmt.Sprintf("a.distance_m <= $%d", len(params)))
	}
	titlePattern := ""
	if normalized.TitleSearch != "" {
		params = append(params, "%"+database.EscapeLike(normalized.TitleSearch)+"%")
		titlePattern = fmt.Sprintf("$%d", len(params))
		match := ownTitleMatches(titlePattern)
		if scope == wholeOuting {
			match = "(" + match + " OR (a.id IN (SELECT outing_id FROM title_matches)) IS TRUE)"
		}
		conditions = append(conditions, match)
	}
	if normalized.GearID != "" {
		params = append(params, normalized.gear)
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM activity_gear_assignments aga WHERE aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary' AND aga.gear_id = $%d)", len(params)))
	}
	ownTag := ""
	if normalized.TagName != "" {
		params = append(params, normalized.TagName)
		ownTag = taggedActivitySQL(fmt.Sprintf("$%d", len(params)))
		tagged := ownTag
		if scope == wholeOuting {
			tagged = "(" + ownTag + " OR " + database.OutingsWithSQL("$1", ownTag) + ")"
		}
		conditions = append(conditions, tagged)
	}
	return &activitySelectionPlan{
		Conditions:   visibleUnlessNamed(conditions, len(normalized.ActivityIDs) > 0),
		Params:       params,
		OwnTag:       ownTag,
		TitlePattern: titlePattern,
	}
}

// taggedActivitySQL is the condition that an activity a has a tag with the name.
// name is a parameter of the query, $1 the id of the user.
func taggedActivitySQL(name string) string {
	return "a.id IN (SELECT at.activity_id FROM activity_tags at JOIN tags t ON t.id = at.tag_id" +
		" WHERE t.user_id = $1 AND lower(t.name) = lower(" + name + "))"
}

// periodBound limits the start of an activity.
type periodBound struct {
	operator string
	at       time.Time
}

// resolveActivityPeriod returns the limits of the criteria on the start. Without
// any it sets the default number of days, unless activities are named or the
// whole history is wanted.
func resolveActivityPeriod(criteria *activitySelectionCriteria, now time.Time, defaultDays int) (bounds []periodBound, defaultDaysApplied bool) {
	defaultDaysApplied = criteria.applyPeriodDefault(defaultDays)
	if criteria.Days != nil {
		bounds = append(bounds, periodBound{">=", sinceDate(now.UTC(), *criteria.Days)})
	}
	return criteria.dates.bounds(bounds), defaultDaysApplied
}

func (criteria *activitySelectionCriteria) applyPeriodDefault(defaultDays int) bool {
	hasExplicitTimeBound := criteria.Days != nil || criteria.DateFrom != "" || criteria.DateTo != ""
	if hasExplicitTimeBound {
		criteria.AllHistory = false
	} else if len(criteria.ActivityIDs) == 0 && !criteria.AllHistory && defaultDays > 0 {
		criteria.Days = &defaultDays
		return true
	}
	return false
}

// Place and segment searches retain a lower bound even with only an end date.
func (dates activityDates) withDefaultStart(now time.Time, days int) []periodBound {
	if dates.start == nil {
		dates.start = new(sinceDate(now, days))
	}
	return dates.bounds(nil)
}

func (dates activityDates) bounds(bounds []periodBound) []periodBound {
	if dates.start != nil {
		bounds = append(bounds, periodBound{">=", *dates.start})
	}
	if dates.end != nil {
		bounds = append(bounds, periodBound{"<", dates.end.AddDate(0, 0, 1)})
	}
	return bounds
}

type activityDates struct {
	start, end *time.Time
}

func parseRecordingDates(start, end string) (activityDates, error) {
	parse := func(value, field string) (*time.Time, error) {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, nil
		}
		date, err := parseDateOnly(value)
		if err != nil {
			return nil, agent.ToolInputError(field + " must be YYYY-MM-DD")
		}
		return &date, nil
	}
	from, err := parse(start, "date_from")
	if err != nil {
		return activityDates{}, err
	}
	to, err := parse(end, "date_to")
	if err != nil {
		return activityDates{}, err
	}
	if from != nil && to != nil && from.After(*to) {
		return activityDates{}, agent.ToolInputError("date_to precedes date_from")
	}
	return activityDates{from, to}, nil
}

func normalizeActivitySelectionCriteria(criteria activitySelectionCriteria) (activitySelectionCriteria, error) {
	c, err := normalizeActivityFilters(criteria)
	if err != nil {
		return c, err
	}
	c.dates, err = parseRecordingDates(c.DateFrom, c.DateTo)
	return c, err
}

func validateDistanceBound(field string, km *float64) error {
	if km == nil {
		return nil
	}
	if *km < 0 {
		return agent.ToolInputError(field + " must be non-negative")
	}
	// The database compares distances in metres, which can overflow even for finite kilometres.
	if !activityutil.IsFinite(*km * 1000) {
		return distanceRangeError(field)
	}
	return nil
}

// Normalize shared filters before applying the caller's date contract.
func normalizeActivityFilters(criteria activitySelectionCriteria) (activitySelectionCriteria, error) {
	criteria.SportType = strings.TrimSpace(criteria.SportType)
	criteria.SportQuery = strings.TrimSpace(criteria.SportQuery)
	criteria.DateFrom = strings.TrimSpace(criteria.DateFrom)
	criteria.DateTo = strings.TrimSpace(criteria.DateTo)
	criteria.TitleSearch = strings.TrimSpace(criteria.TitleSearch)
	criteria.GearID = strings.TrimSpace(criteria.GearID)
	criteria.TagName = strings.TrimSpace(criteria.TagName)
	criteria.CountryCodes = normalizeAgentCountryCodes(criteria.CountryCodes)

	if criteria.Days != nil && *criteria.Days <= 0 {
		return criteria, agent.ToolInputError("days must be positive")
	}
	if err := validateDistanceBound("min_distance_km", criteria.MinDistanceKM); err != nil {
		return criteria, err
	}
	if err := validateDistanceBound("max_distance_km", criteria.MaxDistanceKM); err != nil {
		return criteria, err
	}
	if criteria.MinDistanceKM != nil && criteria.MaxDistanceKM != nil && *criteria.MinDistanceKM > *criteria.MaxDistanceKM {
		return criteria, agent.ToolInputError("min_distance_km exceeds max_distance_km")
	}
	if criteria.GearID != "" {
		gear, err := uuid.Parse(criteria.GearID)
		if err != nil {
			return criteria, agent.ToolInputError("gear_id must be a UUID")
		}
		criteria.gear = gear
	}
	if err := resolveSelectionSport(&criteria); err != nil {
		return criteria, err
	}
	activityIDs := make([]string, 0, len(criteria.ActivityIDs))
	seen := make(map[string]bool, len(criteria.ActivityIDs))
	for _, raw := range criteria.ActivityIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			return criteria, agent.ToolInputError("activity_ids must contain UUIDs")
		}
		canonical := parsed.String()
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		activityIDs = append(activityIDs, canonical)
	}
	criteria.ActivityIDs = activityIDs
	return criteria, nil
}

func resolveSelectionSport(criteria *activitySelectionCriteria) error {
	if criteria.SportQuery != "" {
		match, ok := sport.ResolveNaturalSportQuery(criteria.SportQuery)
		if !ok {
			return agent.ToolInputError("unknown sport_query")
		}
		if criteria.SportType != "" && criteria.SportType != match.Tuple.SportType {
			return agent.ToolInputError("sport_query conflicts with sport_type")
		}
		criteria.SportType = match.Tuple.SportType
		if match.Tuple.SubType != "" && criteria.SubType != nil && *criteria.SubType != match.Tuple.SubType {
			return agent.ToolInputError("sport_query conflicts with sub_type")
		}
		if match.Tuple.SubType != "" && criteria.SubType == nil {
			criteria.SubType = &match.Tuple.SubType
		}
		return applySportQueryModifierPatch(criteria, match.Patch)
	}
	return nil
}

// maxReplayedActivityIDs is the longest list of IDs a later request repeats.
const maxReplayedActivityIDs = 50

// enteredActivityIDs counts the IDs a call named, also in the format of
// earlier bulk changes.
func enteredActivityIDs(args json.RawMessage) int {
	type named struct {
		ActivityIDs []json.RawMessage `json:"activity_ids"`
	}
	var in struct {
		named
		Selection named `json:"selection"`
	}
	// A field of another type leaves the rest readable.
	_ = json.Unmarshal(args, &in)
	return max(len(in.ActivityIDs), len(in.Selection.ActivityIDs))
}

// limitEnteredActivityIDs is limitActivityIDs for the shown arguments of a call.
func limitEnteredActivityIDs(args any) {
	fields, _ := args.(map[string]any)
	ids, _ := fields["activity_ids"].([]any)
	if len(ids) <= maxShownActivityIDs {
		return
	}
	delete(fields, "activity_ids")
	fields["activity_id_count"], fields["activity_id_examples"] = len(ids), ids[:maxShownActivityIDs]
}

// limitActivityIDs shows a short list of named recordings and only the size of
// a long one with some examples.
func limitActivityIDs(out map[string]any, ids []string) {
	switch {
	case len(ids) == 0:
	case len(ids) <= maxShownActivityIDs:
		out["activity_ids"] = ids
	default:
		out["activity_id_count"], out["activity_id_examples"] = len(ids), sampleStrings(ids, maxShownActivityIDs)
	}
}

func activitySelectionCriteriaResponse(criteria activitySelectionCriteria, defaultDaysApplied bool) map[string]any {
	out := map[string]any{}
	limitActivityIDs(out, criteria.ActivityIDs)
	if criteria.SportQuery != "" {
		out["sport_query"] = criteria.SportQuery
	}
	if criteria.SportType != "" {
		out["sport_type"] = criteria.SportType
	}
	if criteria.SubType != nil {
		out["sub_type"] = *criteria.SubType
	}
	if criteria.Days != nil {
		out["days"] = *criteria.Days
	}
	if criteria.DateFrom != "" {
		out["date_from"] = criteria.DateFrom
	}
	if criteria.DateTo != "" {
		out["date_to"] = criteria.DateTo
	}
	if criteria.MinDistanceKM != nil {
		out["min_distance_km"] = *criteria.MinDistanceKM
	}
	if criteria.MaxDistanceKM != nil {
		out["max_distance_km"] = *criteria.MaxDistanceKM
	}
	if criteria.TitleSearch != "" {
		out["title_search"] = criteria.TitleSearch
	}
	if criteria.GearID != "" {
		out["gear_id"] = criteria.GearID
	}
	if criteria.TagName != "" {
		out["tag_name"] = criteria.TagName
	}
	if criteria.IsElectric != nil {
		out["is_electric"] = *criteria.IsElectric
	}
	if criteria.IsIndoor != nil {
		out["is_indoor"] = *criteria.IsIndoor
	}
	if criteria.IsVirtual != nil {
		out["is_virtual"] = *criteria.IsVirtual
	}
	if criteria.IsCommute != nil {
		out["is_commute"] = *criteria.IsCommute
	}
	if len(criteria.CountryCodes) > 0 {
		out["country_codes"] = criteria.CountryCodes
	}
	if criteria.AllHistory {
		out["all_history"] = true
	}
	if defaultDaysApplied {
		out["default_days_applied"] = true
	}
	return out
}

func applySportQueryModifierPatch(criteria *activitySelectionCriteria, patch sport.ModifierPatch) error {
	for _, m := range []struct {
		field    string
		selected **bool
		implied  *bool
	}{
		{"is_electric", &criteria.IsElectric, patch.IsElectric},
		{"is_indoor", &criteria.IsIndoor, patch.IsIndoor},
		{"is_virtual", &criteria.IsVirtual, patch.IsVirtual},
		{"is_commute", &criteria.IsCommute, patch.IsCommute},
	} {
		if m.implied == nil {
			continue
		}
		if *m.selected == nil {
			*m.selected = m.implied
		} else if criteria.statisticsRead && **m.selected != *m.implied {
			return agent.ToolInputError("sport_query conflicts with " + m.field)
		}
	}
	return nil
}
