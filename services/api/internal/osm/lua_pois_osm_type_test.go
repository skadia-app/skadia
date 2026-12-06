package osm

import (
	"regexp"
	"strings"
	"testing"
)

// Every row the import writes to osm_pois must carry its OSM object type:
// the column is NOT NULL and (osm_type, osm_id) is the POI identity. A new
// tables.pois:insert without osm_type would make osm2pgsql fail on import.
func TestLuaPOIInsertsSetOSMType(t *testing.T) {
	script := string(LuaScript)
	starts := regexp.MustCompile(`tables\.pois:insert\(\{`).FindAllStringIndex(script, -1)
	if len(starts) == 0 {
		t.Fatal("no tables.pois:insert found in skadia-osm.lua")
	}
	osmType := regexp.MustCompile(`(?m)^\s*osm_type\s*=`)
	for _, loc := range starts {
		body := script[loc[1]:]
		end := strings.Index(body, "})")
		if end < 0 {
			t.Fatalf("unterminated tables.pois:insert at offset %d", loc[0])
		}
		body = body[:end]
		if !osmType.MatchString(body) {
			line := strings.Count(script[:loc[0]], "\n") + 1
			t.Errorf("tables.pois:insert at skadia-osm.lua:%d does not set osm_type", line)
		}
	}
	if !strings.Contains(script, "{ column = 'osm_type', type = 'text',     not_null = true }") {
		t.Error("osm_pois table definition lost its NOT NULL osm_type column")
	}
}
