package tools

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// hintedColumns are the columns the tool description has to name.
var hintedColumns = map[string][]string{
	"activities":             {"elapsed_time_s", "moving_time_s"},
	"activity_stops":         {"activity_id", "duration_s"},
	"activity_intervals":     {"activity_id", "duration_s"},
	"activity_photos":        {"activity_id", "duration_s"},
	"activity_detected_laps": {"activity_id", "elapsed_time_s", "avg_heart_rate"},
	"activity_laps":          {"activity_id", "total_elapsed_time_s"},
	"activity_splits":        {"activity_id", "total_elapsed_time_s"},
	"activity_tags":          {"activity_id", "tag_id"},
	"tags":                   {"id", "name"},
	"automation_rules":       {"id", "name", "is_active", "priority"},
	"planned_routes":         {"id", "name", "sport_type", "total_distance_m", "estimated_time_min"},
	"devices":                {"id", "type", "custom_name", "product_name"},
}

func TestSQLColumnHintsMatchTheDatabase(t *testing.T) {
	encoded, err := json.Marshal(sqlColumnHints)
	if err != nil {
		t.Fatal(err)
	}
	if size := len(encoded) - 2; size > 600 {
		t.Errorf("the hints take %d bytes, want at most 600", size)
	}
	if !strings.HasSuffix(RunSQLTool().Description, sqlColumnHints) {
		t.Error("the tool description lacks the hints")
	}
	columns := databaseColumns(t)
	words := regexp.MustCompile(`\w+`).FindAllString(sqlColumnHints, -1)
	known := []string{"ST_AsText", "_s", "_m", "_min"}
	for table, names := range hintedColumns {
		known = append(append(known, table), names...)
		for _, name := range append([]string{table}, names...) {
			if !slices.Contains(words, name) {
				t.Errorf("the hints do not name %s of %s", name, table)
			}
		}
		for _, name := range names {
			if !columns[table+"."+name] {
				t.Errorf("%s.%s does not exist", table, name)
			}
		}
	}
	for _, word := range words {
		if strings.Contains(word, "_") && !slices.Contains(known, word) {
			t.Errorf("the hints name %s, which this test does not check", word)
		}
	}
}

func TestSegmentSkillNamesRealColumns(t *testing.T) {
	skills, err := agent.LoadSkills("")
	if err != nil {
		t.Fatal(err)
	}
	columns := databaseColumns(t)
	tables := regexp.MustCompile(`(?m)^(\w+): ((?:.*\n?)(?:^\s+.*\n?)*)`).FindAllStringSubmatch(skills["segments"].SchemaExcerpt, -1)
	if len(tables) != 3 {
		t.Fatalf("found %d tables in the excerpt, want 3", len(tables))
	}
	for _, table := range tables {
		for column := range strings.SplitSeq(table[2], ",") {
			if fields := strings.Fields(column); len(fields) > 0 && !columns[table[1]+"."+fields[0]] {
				t.Errorf("%s.%s does not exist", table[1], fields[0])
			}
		}
	}
}

// databaseColumns returns every "table.column" of the installed schema that
// free queries do not leave out.
func databaseColumns(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := testdb.Open(t).Query(t.Context(), `SELECT table_name::text, column_name::text FROM information_schema.columns WHERE table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		if agent.SQLColumnShown(table, column) {
			out[table+"."+column] = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
