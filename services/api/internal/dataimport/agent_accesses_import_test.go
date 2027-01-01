package dataimport

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const allLegacyScopes = `["activities", "health", "gear", "documents", "photos", "planning", "routes", "tags", "sql"`

func TestImportAssistantAccess(t *testing.T) {
	stamps := func(row map[string]any) map[string]any {
		row["user_id"] = uuid.NewString()
		row["created_at"] = "2020-02-03T04:05:06Z"
		row["updated_at"] = "2020-02-05T04:05:06Z"
		return row
	}
	access := func(kind string, scopes ...any) map[string]any {
		if scopes == nil {
			scopes = []any{}
		}
		return stamps(map[string]any{
			"id": uuid.NewString(), "kind": kind, "read_scopes": scopes,
			"write_enabled": true, "allowed_write_tools": []any{"create_gear", "later_tool"},
		})
	}
	old := func(text, write bool, tools any) map[string]any {
		return stamps(map[string]any{
			"chat_expose_document_extracted_data": text, "chat_write_tools_enabled": write, "chat_allowed_write_tools": tools,
		})
	}
	const written = " 2020-02-03 2020-02-05"
	for _, test := range []struct {
		name    string
		archive zipBuildOpts
		want    string
		skipped int
	}{
		{"new archive", zipBuildOpts{agentAccesses: []map[string]any{access("assistant", "gear", "later_scope")}},
			`["gear", "later_scope"] true ["create_gear", "later_tool"]` + written, 0},
		{"nothing readable", zipBuildOpts{agentAccesses: []map[string]any{access("assistant")}},
			`[] true ["create_gear", "later_tool"]` + written, 0},
		{"unknown kind", zipBuildOpts{agentAccesses: []map[string]any{access("later_kind", "health"), access("assistant", "gear")}},
			`["gear"] true ["create_gear", "later_tool"]` + written, 1},
		{"old archive with document text", zipBuildOpts{chatUserPreferences: []map[string]any{old(true, true, []any{"create_gear"})}},
			allLegacyScopes + `, "documents_text"] true ["create_gear"]` + written, 0},
		{"old archive without document text", zipBuildOpts{chatUserPreferences: []map[string]any{old(false, false, []any{})}},
			allLegacyScopes + `] false []` + written, 0},
		{"old archive with an invalid list", zipBuildOpts{chatUserPreferences: []map[string]any{old(false, true, map[string]any{"create_gear": true})}},
			allLegacyScopes + `] true []` + written, 0},
		{"new file wins", zipBuildOpts{
			agentAccesses:       []map[string]any{access("assistant", "tags")},
			chatUserPreferences: []map[string]any{old(true, false, []any{})},
		}, `["tags"] true ["create_gear", "later_tool"]` + written, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := testDB(t)
			userID := createTestUser(t, pool)
			ctx := context.Background()
			// The table replaces what the target account has.
			if test.archive.agentAccesses != nil {
				if _, err := pool.Exec(ctx, `INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '["photos"]')`, userID); err != nil {
					t.Fatal(err)
				}
			}
			result, err := newEngine(pool).RunImport(ctx, ImportInput{
				Source: openZipSource(t, buildExportZip(t, test.archive)), TargetUserID: userID,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.EntitiesFailed != 0 || result.EntitiesSkipped != test.skipped {
				t.Fatalf("failed %d, skipped %d, errors %v", result.EntitiesFailed, result.EntitiesSkipped, result.Errors)
			}
			if test.skipped > 0 && !strings.Contains(strings.Join(result.Warnings, "\n"), "unknown kind of access") {
				t.Errorf("warnings = %v", result.Warnings)
			}
			var rows int
			var got string
			if err := pool.QueryRow(ctx, `
				SELECT count(*), min(format('%s %s %s %s %s', read_scopes, write_enabled::text, allowed_write_tools,
				       to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD')))
				FROM agent_accesses WHERE user_id = $1`, userID).Scan(&rows, &got); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || got != test.want {
				t.Fatalf("%d rows, access = %s\nwant           %s", rows, got, test.want)
			}
		})
	}
}

// Without a row the assistant has its default rights. An archive that brings
// none must therefore leave the closed areas of the account alone.
func TestImportWithoutAccessKeepsRights(t *testing.T) {
	broken := map[string]any{"id": uuid.NewString(), "kind": "assistant", "read_scopes": []any{"health"}, "write_enabled": "maybe", "allowed_write_tools": []any{}}
	for _, test := range []struct {
		name    string
		archive zipBuildOpts
		failed  int
	}{
		{"no file", zipBuildOpts{}, 0},
		{"account without a stored row", zipBuildOpts{agentAccesses: []map[string]any{}}, 0},
		{"unknown kind only", zipBuildOpts{agentAccesses: []map[string]any{{"id": uuid.NewString(), "kind": "later_kind", "read_scopes": []any{"health"}}}}, 0},
		{"row that cannot be stored", zipBuildOpts{agentAccesses: []map[string]any{broken}}, 1},
		{"old archive without a row", zipBuildOpts{chatUserPreferences: []map[string]any{}}, 0},
		{"old archive", zipBuildOpts{chatUserPreferences: []map[string]any{{"chat_write_tools_enabled": true, "chat_expose_document_extracted_data": true}}}, 0},
	} {
		t.Run(test.name, func(t *testing.T) { testImportKeepsRights(t, test.archive, test.failed) })
	}
}

func testImportKeepsRights(t *testing.T, archive zipBuildOpts, failed int) {
	t.Helper()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '["photos"]')`, userID); err != nil {
		t.Fatal(err)
	}
	result, err := newEngine(pool).RunImport(ctx, ImportInput{
		Source: openZipSource(t, buildExportZip(t, archive)), TargetUserID: userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.EntitiesFailed != failed || len(result.Errors) != failed {
		t.Fatalf("failed %d, errors %v; want %d", result.EntitiesFailed, result.Errors, failed)
	}
	if told := strings.Contains(strings.Join(result.Warnings, "\n"), "keeps its own rights"); told != (len(archive.chatUserPreferences) > 0) {
		t.Errorf("warnings = %v", result.Warnings)
	}
	var scopes string
	if err := pool.QueryRow(ctx, `SELECT read_scopes::text FROM agent_accesses WHERE user_id = $1`, userID).Scan(&scopes); err != nil {
		t.Fatal(err)
	}
	if scopes != `["photos"]` {
		t.Fatalf("read scopes = %s", scopes)
	}
}

// External accesses belong to this installation, because no archive brings
// their keys. An import leaves them alone and creates none.
func TestImportLeavesExternalAccesses(t *testing.T) {
	row := func(kind string, name any) map[string]any {
		return map[string]any{
			"id": uuid.NewString(), "user_id": uuid.NewString(), "kind": kind, "name": name, "read_scopes": []any{"health"},
			"write_enabled": true, "allowed_write_tools": []any{"create_gear"},
			"created_at": "2020-02-03T04:05:06Z", "updated_at": "2020-02-05T04:05:06Z",
		}
	}
	pool := testDB(t)
	userID := createTestUser(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '["photos"]')`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		WITH access AS (INSERT INTO agent_accesses (user_id, kind, name, read_scopes) VALUES ($1, 'external', 'Here', '["gear"]') RETURNING id)
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, access_id)
		SELECT $1, 'Here', 'ska_abcdefgh', md5(id::text) || md5(id::text), '{agent:access}', id FROM access`, userID); err != nil {
		t.Fatal(err)
	}
	result, err := newEngine(pool).RunImport(ctx, ImportInput{
		Source: openZipSource(t, buildExportZip(t, zipBuildOpts{agentAccesses: []map[string]any{
			row("external", "Elsewhere"), row("assistant", nil), row("external", "Elsewhere too"),
		}})), TargetUserID: userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.EntitiesFailed != 0 || result.EntitiesSkipped != 2 || strings.Count(strings.Join(result.Warnings, "\n"), "an external access needs a new key") != 2 {
		t.Errorf("failed %d, skipped %d, warnings %v", result.EntitiesFailed, result.EntitiesSkipped, result.Warnings)
	}
	var got string
	if err := pool.QueryRow(ctx, `
		SELECT string_agg(concat_ws(' ', a.kind, a.name, a.read_scopes, k.revoked_at IS NULL AND k.id IS NOT NULL), ', ' ORDER BY a.kind)
		FROM agent_accesses a LEFT JOIN user_api_keys k ON k.access_id = a.id WHERE a.user_id = $1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `assistant ["health"] f, external Here ["gear"] t`; got != want {
		t.Fatalf("accesses = %s\nwant       %s", got, want)
	}
}
