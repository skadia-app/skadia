// Package dbrole names the restricted roles provisioned by migrations.
package dbrole

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// Role bases also identify legacy DSNs during upgrades. Never grant privileges
// or set passwords on the unqualified names.
const (
	Readonly = "skadia_readonly"
	Tiles    = "skadia_tiles"
	SQLAgent = "skadia_sql_agent"
	Request  = "skadia_request"
	API      = "skadia_api"
	MapWork  = "skadia_mapwork"
	ML       = "skadia_ml"
)

var simpleDatabase = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,45}$`)

// ForDatabase mirrors public.skadia_db_role. Keep names within PostgreSQL's
// 63-byte identifier limit and use disjoint suffixes for hashed database names.
func ForDatabase(base, database string) string {
	if simpleDatabase.MatchString(database) {
		return base + "_" + database
	}
	sum := sha256.Sum256([]byte(database))
	return base + "__" + hex.EncodeToString(sum[:20])
}
