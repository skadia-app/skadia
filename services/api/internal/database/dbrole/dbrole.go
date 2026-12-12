// Package dbrole names the PostgreSQL roles that the migrations create and
// that Go code refers to. It has no dependencies, so packages that the
// database package imports can use the names without an import cycle.
package dbrole

// Tiles is the least-privilege login role the tile server connects with.
// The tile-server-role migration creates it without a password.
const Tiles = "skadia_tiles"

// SQLAgent is the least-privilege NOLOGIN role used via SET LOCAL ROLE by the
// SQL Agent (run_sql) with SELECT grants restricted to the exact TableWhitelist.
const SQLAgent = "skadia_sql_agent"

// Readonly is the read-only login used for agent queries.
const Readonly = "skadia_readonly"
