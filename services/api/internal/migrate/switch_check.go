package migrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// strayLinks find what an installation can hold from before the database
// checked it: rows that tie the data of one account to that of another. The
// rules of the database refuse new ones. The condition selects them from the
// table under the name t.
var strayLinks = func() []struct{ table, condition, remedy string } {
	const tag = " Remove them: DELETE FROM %s t WHERE %s;"
	const share = " Its owner makes each of these objects private and shares it again: SELECT t.id FROM %s t WHERE %s;"
	shared := func(owner string) string {
		return "EXISTS (SELECT FROM object_access_scopes s WHERE s.id = t.access_scope_id AND s.owner_kind = 'user' AND s.owner_user_id IS DISTINCT FROM t." + owner + ")"
	}
	return []struct{ table, condition, remedy string }{
		{"route_tags", "(SELECT r.user_id FROM planned_routes r WHERE r.id = t.route_id) IS DISTINCT FROM (SELECT g.user_id FROM tags g WHERE g.id = t.tag_id)",
			"links between a route and a tag of another account." + tag},
		{"activity_tag_removals", "(SELECT a.user_id FROM activities a WHERE a.id = t.activity_id) IS DISTINCT FROM (SELECT g.user_id FROM tags g WHERE g.id = t.tag_id)",
			"links between an activity and a tag of another account." + tag},
		{"segments", shared("created_by"), "segments shared through another account." + share},
		{"target_places", shared("owner_user_id"), "places shared through another account." + share},
		{"target_regions", shared("owner_user_id"), "regions shared through another account." + share},
		{"target_collections", shared("owner_user_id"), "collections shared through another account." + share},
	}
}()

// CheckSwitch returns an error unless the server can change to logins of its
// own now: the schema fits this program, no server or ML service works with
// the database, and no account uses rows of another. The error names every
// problem and its remedy. The check only reads.
func CheckSwitch(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := RequireCurrentSchema(ctx, tx); err != nil {
			return fmt.Errorf("%w. Start the installation once with this version before", err)
		}
		var problems []error
		var sessions int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend'
			AND pid <> pg_backend_pid() AND usename IN (SELECT public.skadia_server_logins())`).Scan(&sessions); err != nil {
			return fmt.Errorf("look for running servers: %w", err)
		}
		if sessions > 0 {
			problems = append(problems, fmt.Errorf("a server, the ML service or another program still works with the database (%d connections). Stop them first", sessions))
		}
		links, err := FindStrayLinks(ctx, tx)
		if err != nil {
			return err
		}
		for _, link := range links {
			problems = append(problems, errors.New(link))
		}
		if len(links) > 0 {
			problems = append(problems, errors.New(StrayLinkHelp))
		}
		return errors.Join(problems...)
	})
}

// StrayLinkHelp says how to run the SQL that FindStrayLinks names.
const StrayLinkHelp = "run the SQL in Compose with: ./scripts/compose.sh exec postgres psql -U skadia -d skadia"

// FindStrayLinks names each table with rows that tie the data of one account
// to that of another, with their number and the remedy.
func FindStrayLinks(ctx context.Context, q schemaVersionQuerier) ([]string, error) {
	var found []string
	for _, link := range strayLinks {
		var rows int
		if err := q.QueryRow(ctx, "SELECT count(*) FROM "+link.table+" t WHERE "+link.condition).Scan(&rows); err != nil {
			return nil, fmt.Errorf("check %s: %w", link.table, err)
		}
		if rows > 0 {
			found = append(found, fmt.Sprintf("%s: %d "+link.remedy, link.table, rows, link.table, link.condition))
		}
	}
	return found, nil
}
