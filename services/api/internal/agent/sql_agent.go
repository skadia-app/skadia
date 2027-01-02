package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/queryrights"
)

var sqlCatalogNames = regexp.MustCompile(`(?i)\b(pg_catalog|pg_stat|information_schema|_timescaledb_[a-z0-9_]+)\b`)
var sqlBlocklist = regexp.MustCompile(`(?i)\b(pg_read_file|lo_import|DO\s+\$|pg_sleep)\b`)

// Words of commands that also occur in titles. They are allowed in a plain
// text value and nowhere else.
var sqlCommandWords = regexp.MustCompile(`(?i)\b(copy|set\s+role|set\s+session)\b`)
var sqlPlaceholder = regexp.MustCompile(`\$\d+`)

// sqlUserIDFilter also covers values and comments. SQLQuery.scan reads the names.
var sqlUserIDFilter = regexp.MustCompile(`(?i)\buser_id\s*=`)
var sqlRoleKeywords = regexp.MustCompile(`(?i)\b(current_user|session_user|current_role)\b`)
var sqlWriteKeywords = regexp.MustCompile(`(?i)^\s*(insert|update|delete|drop|alter|create)\b`)

// TableWhitelist defines the exact 41 tables accessible to the SQL Agent.
// Must remain 1:1 synchronized with the SELECT grants of the dedicated
// skadia_sql_agent NOLOGIN role (34 RLS-protected tables + 7 public osm_* tables).
var TableWhitelist = map[string]bool{
	// Activity tables (15 — all RLS-protected)
	"activities":                true,
	"activity_laps":             true,
	"activity_splits":           true,
	"activity_intervals":        true,
	"activity_detected_laps":    true,
	"activity_climbs":           true,
	"activity_geo_tags":         true,
	"activity_stops":            true,
	"activity_rr_intervals":     true,
	"activity_photos":           true,
	"activity_gear_assignments": true,
	"activity_weather":          true,
	"activity_enrichments":      true,
	"activity_sensors":          true,
	"activity_value_decisions":  true,

	// Health tables (4 — all RLS-protected)
	"health_snapshots":      true,
	"health_sleep":          true,
	"health_weight_entries": true,
	"health_daily_summary":  true,

	// Gear tables (4 — all RLS-protected)
	"gear":                   true,
	"gear_components":        true,
	"gear_service_events":    true,
	"gear_service_intervals": true,

	// Segment tables (2 — both RLS-protected)
	"segments":        true,
	"segment_efforts": true,

	// Training & analytics features (2 — both RLS-protected)
	"pmc_daily":           true,
	"user_daily_features": true,

	// Tag tables (2 — both RLS-protected)
	"tags":          true,
	"activity_tags": true,

	// Routes, rules, devices & workouts (5 — all RLS-protected)
	"planned_routes":   true,
	"automation_rules": true,
	"devices":          true,
	"workouts":         true,
	"workout_steps":    true,

	// Public OSM tables (7 — no user data)
	"osm_pois":           true,
	"osm_ways":           true,
	"osm_pistes":         true,
	"osm_glaciers":       true,
	"osm_wetlands":       true,
	"osm_routes":         true,
	"osm_import_regions": true,
}

var errSQLIDFormat = errors.New("unexpected format of an id column")

type SQLAgent struct {
	db *database.DB
}

func NewSQLAgent(db *database.DB) *SQLAgent {
	return &SQLAgent{db: db}
}

// ValidateSQL checks a query in the form ExecuteSQL would run.
func ValidateSQL(sql string) error {
	return NewSQLQuery(sql).Validate()
}

// Validate decides whether the query may run at all. The data areas and the
// account's rows are separate checks.
func (q SQLQuery) Validate() error {
	sql := q.Text
	if sqlCatalogNames.MatchString(sql) {
		return sqlCatalog
	}
	commands := sql
	if q.err == nil {
		commands = q.scan.commandText()
	}
	if sqlBlocklist.MatchString(sql) || sqlCommandWords.MatchString(commands) || sqlPlaceholder.MatchString(sql) || sqlUserIDFilter.MatchString(sql) ||
		q.scan.comparesUserID() || sqlRoleKeywords.MatchString(sql) || sqlWriteKeywords.MatchString(sql) {
		return sqlOperation
	}

	analysis := q.analysis
	if q.err != nil || analysis.MultiStatement || analysis.FirstToken == "" {
		return sqlStatement
	}
	if (!isKeyword(analysis.FirstToken, "select") && !isKeyword(analysis.FirstToken, "with")) ||
		len(analysis.UnsafeKeywords) > 0 || len(analysis.UnsafeFunctions) > 0 {
		return sqlOperation
	}
	for _, table := range analysis.Tables {
		if !TableWhitelist[table] {
			return sqlSource
		}
	}
	return nil
}

// ExecuteSQL reports overflow of the tool's row cap, not of a LIMIT in the SQL.
// Tables outside areas return no rows; the database decides that, whatever
// AnalyzeSQL recognizes in the query.
func (a *SQLAgent) ExecuteSQL(ctx context.Context, sql, userID string, areas []ReadScope, maxRows int) ([]map[string]any, bool, error) {
	if err := a.checkReader(ctx, userID); err != nil {
		return nil, false, err
	}

	query := NewSQLQuery(sql)
	if err := query.Validate(); err != nil {
		return nil, false, fmt.Errorf("SQL validation failed: %w", err)
	}
	if current, err := a.currentSQLTables(ctx, userID, query.Tables()); err != nil {
		return nil, false, err
	} else if len(current) != len(query.Tables()) {
		return nil, false, sqlSource
	}
	// The checks above have read the query as it was sent.
	limited, err := limitSQLColumns(query.Text)
	if err != nil {
		return nil, false, err
	}
	var result []map[string]any
	var more bool
	err = a.withSQLReader(ctx, userID, areas, func(tx pgx.Tx) error {
		if other, err := queryrights.NamesOther(ctx, tx, query.scan.fields()); err != nil {
			return err
		} else if other {
			return sqlOperation
		}
		queryCtx, stop := context.WithCancel(ctx)
		defer stop()
		rows, err := tx.Query(queryCtx, limited)
		if err != nil {
			return sqlQueryError(err)
		}
		defer rows.Close()
		result, more, err = collectRows(rows, maxRows, AccessFrom(ctx).IsExternal())
		if err != nil || more {
			// Close alone drains the entire query. Cancel the remaining work before
			// closing, then roll back this read-only transaction.
			stop()
			return sqlQueryError(err)
		}
		return nil
	})
	return result, more, err
}

func (a *SQLAgent) withSQLReader(ctx context.Context, userID string, areas []ReadScope, read func(pgx.Tx) error) error {
	tx, err := a.db.ReadonlyPool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// scanSQL reads a backslash in '...' as an ordinary character.
	if tx.Conn().PgConn().ParameterStatus("standard_conforming_strings") != "on" {
		return errors.New("free queries need standard_conforming_strings = on")
	}
	agentRole, err := verifyReadonlyRole(ctx, tx)
	if err != nil {
		return err
	}
	// Set RLS context BEFORE switching to skadia_sql_agent so
	// skadia_sql_agent itself requires zero EXECUTE privilege on set_config.
	if err := dbaccount.SetAccount(ctx, tx, userID); err != nil {
		return fmt.Errorf("set local rls context: %w", err)
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.sql_agent_areas', $1, true)", sqlAreaSetting(areas)); err != nil {
		return fmt.Errorf("set local data areas: %w", err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{agentRole}.Sanitize()); err != nil {
		return fmt.Errorf("switch to sql agent role: %w", err)
	}
	// Setting the rights needs a superuser login and a start of the program.
	if err := queryrights.Check(ctx, tx); errors.Is(err, queryrights.ErrOpen) {
		return FreeQueriesUnavailableError{}
	} else if err != nil {
		return err
	}

	// Neither operation persists anything. A partial page can also leave
	// the reader cancelled, so always roll back rather than committing.
	return read(tx)
}

// sqlAreaSetting is the value of app.sql_agent_areas. Only known data areas
// get into it.
func sqlAreaSetting(areas []ReadScope) string {
	var names []string
	for _, scope := range readScopes {
		if scope.Kind == ScopeKindArea && slices.Contains(areas, scope.ID) {
			names = append(names, string(scope.ID))
		}
	}
	return strings.Join(names, ",")
}

func closedSQLArea(table string, rights AccessRights) (ReadScope, bool) {
	area, scoped := SQLTableArea(table)
	return area, scoped && !rights.CanRead(area)
}

// ClosedAreas returns the data areas of the tables a query names that
// rights does not open, in display order. It exists for a clear message;
// a table AnalyzeSQL misses yields no rows.
func (q SQLQuery) ClosedAreas(rights AccessRights) []ReadScope {
	closed := map[ReadScope]bool{}
	for _, table := range q.Tables() {
		if area, blocked := closedSQLArea(table, rights); blocked {
			closed[area] = true
		}
	}
	return scopesIn(closed)
}

// journalKept names the tables whose contents the workshop journal keeps once
// an account has switched; they then end at the switch. Dedicated tools
// answer from the journal.
var journalKept = []string{"gear_service_events", "gear_service_intervals"}

func (a *SQLAgent) checkReader(ctx context.Context, userID string) error {
	if a == nil || a.db == nil || a.db.ReadonlyPool == nil {
		return ReaderUnavailableError{}
	}
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("user_id is required")
	}
	return a.db.Accounts.CheckAccount(ctx, userID)
}

func (a *SQLAgent) currentSQLTables(ctx context.Context, userID string, tables []string) ([]string, error) {
	kept := func(table string) bool { return slices.Contains(journalKept, table) }
	if !slices.ContainsFunc(tables, kept) {
		return tables, nil
	}
	switched, err := a.db.WorkshopTakenOver(ctx, userID)
	if err != nil {
		return nil, err
	}
	if switched {
		return slices.DeleteFunc(slices.Clone(tables), kept), nil
	}
	return tables, nil
}

func verifyReadonlyRole(ctx context.Context, tx pgx.Tx) (string, error) {
	var currentUser, database string
	if err := tx.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&currentUser, &database); err != nil {
		return "", fmt.Errorf("verify readonly role: %w", err)
	}
	if expected := dbrole.ForDatabase(dbrole.Readonly, database); currentUser != expected {
		return "", fmt.Errorf("readonly database pool uses role %q, want %q", currentUser, expected)
	}
	return dbrole.ForDatabase(dbrole.SQLAgent, database), nil
}

func collectRows(rows pgx.Rows, maxRows int, external bool) ([]map[string]any, bool, error) {
	if maxRows <= 0 {
		maxRows = 100
		if external {
			maxRows = ExternalSQLRows
		}
	}
	fields := rows.FieldDescriptions()
	names := make(map[string]bool, len(fields))
	for _, field := range fields {
		if names[field.Name] {
			return nil, false, sqlColumnNames
		}
		names[field.Name] = true
	}
	result := make([]map[string]any, 0)
	var budget sqlPageBudget
	for rows.Next() {
		if len(result) == maxRows {
			return result, true, nil
		}
		row, err := readSQLRow(rows)
		if err != nil {
			return nil, false, err
		}
		fits, err := budget.accept(fields, row, len(result), external)
		if err != nil {
			return nil, false, err
		}
		if !fits {
			return result, true, nil
		}
		result = append(result, row)
	}
	// Keep a complete external prefix even if the driver rejected the next
	// row before we could count it. Both callers can ignore a large lookahead.
	if readerRowTooLarge(rows.Err()) && (len(result) == maxRows || external && len(result) > 0) {
		return result, true, nil
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return result, false, nil
}

func readSQLRow(rows pgx.Rows) (map[string]any, error) {
	values, err := rows.Values()
	if err != nil {
		return nil, err
	}
	fields := rows.FieldDescriptions()
	row := make(map[string]any, len(fields))
	for i, field := range fields {
		if row[field.Name], err = readableID(field.DataTypeOID, values[i]); err != nil {
			return nil, err
		}
	}
	return row, nil
}

// readableID turns the driver's bytes for a column of type uuid or uuid[], or
// for an id inside a record, into text that a later query accepts. Values of
// every other type stay as they are.
func readableID(typeOID uint32, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch typeOID {
	case pgtype.UUIDOID:
		id, ok := value.([16]byte)
		if !ok {
			return nil, errSQLIDFormat
		}
		return uuid.UUID(id).String(), nil
	case pgtype.UUIDArrayOID:
		elements, ok := value.([]any)
		if !ok {
			return nil, errSQLIDFormat
		}
		ids := make([]any, len(elements))
		for i, element := range elements {
			var err error
			if ids[i], err = readableID(pgtype.UUIDOID, element); err != nil {
				return nil, err
			}
		}
		return ids, nil
	case pgtype.RecordOID, pgtype.RecordArrayOID:
		return readableRecord(value), nil
	default:
		return value, nil
	}
}

// readableRecord does the same for the fields of a record, also in lists and
// records within it. The driver decodes them by the type each field carries: only
// a uuid becomes [16]byte, while a bytea of any length is a []byte.
func readableRecord(value any) any {
	switch v := value.(type) {
	case [16]byte:
		return uuid.UUID(v).String()
	case []any:
		fields := make([]any, len(v))
		for i, field := range v {
			fields[i] = readableRecord(field)
		}
		return fields
	default:
		return value
	}
}
