package dbutil

import "github.com/jackc/pgx/v5/pgxpool"

// ApplicationName returns the application_name of the sessions of pool, ""
// when it sets none. A server process opens its pool with the name of its
// task worker; pools of command-line subcommands set none.
func ApplicationName(pool *pgxpool.Pool) string {
	if pool == nil {
		return ""
	}
	return pool.Config().ConnConfig.RuntimeParams["application_name"]
}
