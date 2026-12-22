package osm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

const testLookupVersion = 10

func TestReadLookupVersion(t *testing.T) {
	if v, err := ReadLookupVersion(osmtest.ProfilesDir(t, 11)); err != nil || v != 11 {
		t.Fatalf("version %d, err %v; want 11", v, err)
	}
	// The lookups.dat shipped with the stack must parse.
	if v, err := ReadLookupVersion(filepath.Join("..", "..", "..", "..", "config", "brouter", "profiles")); err != nil || v <= 0 {
		t.Fatalf("shipped lookups.dat: version %d, err %v", v, err)
	}
	for name, body := range map[string]string{
		"no version line": "---minorversion:3\n",
		"not a number":    "---lookupversion:x\n",
		"zero":            "---lookupversion:0\n",
		"above int16":     "---lookupversion:40000\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, LookupsFile), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadLookupVersion(dir); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := ReadLookupVersion(""); err == nil {
		t.Error("unset directory: no error")
	}
	if _, err := ReadLookupVersion(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing lookups.dat: err %v", err)
	}
}
