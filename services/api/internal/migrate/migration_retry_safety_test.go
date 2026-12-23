package migrate

import (
	"path"
	"regexp"
	"strings"
	"testing"
)

// The runner applies a migration again when the server aborted its
// transaction to resolve a deadlock (see retryAfterDeadlock). That is only
// correct while the whole migration is one transaction of the runner and the
// lock of the run stays with its session (see Run). These statements would
// break it: they end the transaction of the runner, or they take or release
// a session-level advisory lock, which a rollback does not undo.
func TestMigrationsLeaveNothingBehindWhenTheyFail(t *testing.T) {
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		raw, err := migrationFS.ReadFile(path.Join("migrations", m.name))
		if err != nil {
			t.Fatal(err)
		}
		for _, problem := range retryUnsafeStatements(string(raw)) {
			t.Errorf("%s: %s", m.name, problem)
		}
	}
}

func TestRetryUnsafeStatements(t *testing.T) {
	for name, tc := range map[string]struct {
		sql  string
		want int
	}{
		"plain DDL":                      {"CREATE TABLE t (n int);\nGRANT SELECT ON t TO r;", 0},
		"block with BEGIN and END":       {"DO $$\nBEGIN\n    PERFORM 1;\nEND\n$$;", 0},
		"function body with tag":         {"CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $body$\nBEGIN\n    RETURN 1;\nEND;\n$body$;", 0},
		"words in comments and strings":  {"-- COMMIT; VACUUM t;\n/* CALL p(); */\nCOMMENT ON TABLE t IS 'do not COMMIT; here';", 0},
		"transaction lock in a block":    {"DO $$ BEGIN PERFORM pg_advisory_xact_lock(1); END $$;", 0},
		"numbered tag and parameter":     {"CREATE FUNCTION f(int) RETURNS int LANGUAGE sql AS $f1$ SELECT $1 $f1$;", 0},
		"back to a savepoint":            {"SAVEPOINT s;\nROLLBACK TO SAVEPOINT s;\nRELEASE s;", 0},
		"commit":                         {"CREATE TABLE t (n int);\nCOMMIT;\nCREATE TABLE u (n int);", 1},
		"lower case commit":              {"create table t (n int);\ncommit;", 1},
		"own transaction":                {"BEGIN;\nCREATE TABLE t (n int);\nEND;", 2},
		"start transaction after a note": {"-- first\nSTART TRANSACTION;", 1},
		"prepared transaction":           {"PREPARE TRANSACTION 'later';", 1},
		"session lock in a block":        {"DO $$ BEGIN PERFORM pg_advisory_lock(1); END $$;", 1},
		"session lock, try form":         {"SELECT pg_try_advisory_lock(1);", 1},
		"release of session locks":       {"SELECT pg_advisory_unlock(1);\nSELECT pg_advisory_unlock_all();", 2},
	} {
		t.Run(name, func(t *testing.T) {
			if got := retryUnsafeStatements(tc.sql); len(got) != tc.want {
				t.Fatalf("problems = %q, want %d", got, tc.want)
			}
		})
	}
}

var (
	// Statements of the migration itself, outside function and block bodies.
	retryUnsafeStatement = regexp.MustCompile(`(?i)^(BEGIN|START\s+TRANSACTION|COMMIT|END|ROLLBACK|ABORT|PREPARE\s+TRANSACTION)\b`)
	backToSavepoint      = regexp.MustCompile(`(?i)^ROLLBACK\s+(TRANSACTION\s+|WORK\s+)?TO\b`)
	// Anywhere in the migration, bodies included. The transaction-level
	// locks (pg_advisory_xact_lock) end with the transaction and are fine.
	retryUnsafeAnywhere = regexp.MustCompile(`(?i)\bpg_(try_)?advisory_(lock|unlock)(_shared|_all)?\s*\(`)
)

// retryUnsafeStatements lists what in sql would survive a failed attempt.
func retryUnsafeStatements(sql string) []string {
	code, topLevel := sqlCode(sql)
	var problems []string
	for statement := range strings.SplitSeq(topLevel, ";") {
		statement = strings.TrimSpace(statement)
		if backToSavepoint.MatchString(statement) {
			continue
		}
		if found := retryUnsafeStatement.FindString(statement); found != "" {
			problems = append(problems, "statement "+strings.ToUpper(found)+" ends the transaction of the runner")
		}
	}
	for _, found := range retryUnsafeAnywhere.FindAllString(code, -1) {
		problems = append(problems, strings.TrimSuffix(strings.TrimSpace(found), "(")+" changes a session-level lock, which a rollback does not undo")
	}
	return problems
}

// sqlCode returns sql without comments and string literals (code), and that
// again without the bodies of dollar-quoted strings (topLevel).
func sqlCode(sql string) (code, topLevel string) {
	var all, top strings.Builder
	for i := 0; i < len(sql); {
		rest := sql[i:]
		switch {
		case strings.HasPrefix(rest, "--"):
			i += until(rest, "\n", 0)
		case strings.HasPrefix(rest, "/*"):
			i += until(rest, "*/", 2)
		case rest[0] == '\'':
			// A doubled quote inside a literal ends one literal and starts
			// the next, which removes both just the same.
			i += until(rest[1:], "'", 1) + 1
		case rest[0] == '$':
			tag := dollarTag(rest)
			if tag == "" {
				all.WriteByte(rest[0])
				top.WriteByte(rest[0])
				i++
				continue
			}
			end := until(rest[len(tag):], tag, len(tag)) + len(tag)
			body, _ := sqlCode(rest[len(tag):max(len(tag), end-len(tag))])
			all.WriteString(" " + body + " ")
			top.WriteByte(' ')
			i += end
		default:
			all.WriteByte(rest[0])
			top.WriteByte(rest[0])
			i++
		}
	}
	return all.String(), top.String()
}

// until returns the length of s up to marker, plus skip bytes of the marker,
// or the length of s when the marker is missing.
func until(s, marker string, skip int) int {
	if idx := strings.Index(s, marker); idx >= 0 {
		return idx + skip
	}
	return len(s)
}

var dollarTagPattern = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z_0-9]*)?\$`)

// dollarTag returns the opening tag of a dollar-quoted string at the start of
// s, or "" for a parameter such as $1.
func dollarTag(s string) string {
	return dollarTagPattern.FindString(s)
}
