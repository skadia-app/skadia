package offlinemap

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSchemaMajorMatchesFrontendManifest(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "frontend", "basemap-assets.manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		TilesSchemaMajor *int `json:"tilesSchemaMajor"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.TilesSchemaMajor == nil {
		t.Fatal("frontend/basemap-assets.manifest.json has no tilesSchemaMajor")
	}
	if *m.TilesSchemaMajor != SchemaMajor {
		t.Fatalf("tilesSchemaMajor = %d, SchemaMajor = %d", *m.TilesSchemaMajor, SchemaMajor)
	}
}

func TestParseSchemaVersion(t *testing.T) {
	for _, tc := range []struct {
		in    string
		major int
		ok    bool
	}{
		{`{"version":"4.15.2"}`, 4, true},
		{`{"version":"4"}`, 4, true},
		{`{"version":"v5.0.0"}`, 5, true},
		{`{"version":"12.1"}`, 12, true},
		{`{"version":""}`, 0, false},
		{`{"version":"x.1"}`, 0, false},
		{`{"version":"04.1"}`, 0, false},
		{`{"version":"-1.0"}`, 0, false},
		{`{"version":4}`, 0, false},
		{`{"name":"no version"}`, 0, false},
		{`null`, 0, false},
		{`not json`, 0, false},
	} {
		v, err := ParseSchemaVersion([]byte(tc.in))
		if tc.ok != (err == nil) {
			t.Fatalf("%s: err = %v", tc.in, err)
		}
		if tc.ok && v.Major != tc.major {
			t.Fatalf("%s: major = %d, want %d", tc.in, v.Major, tc.major)
		}
		if !tc.ok && !errors.Is(err, ErrNoSchemaVersion) {
			t.Fatalf("%s: err = %v, want ErrNoSchemaVersion", tc.in, err)
		}
	}
}

func TestCheckSchema(t *testing.T) {
	if err := CheckSchema(SchemaVersion{Raw: "4.1.0", Major: SchemaMajor}); err != nil {
		t.Fatal(err)
	}
	err := CheckSchema(SchemaVersion{Raw: "5.0.0", Major: 5})
	if !errors.Is(err, ErrSchemaMismatch) {
		t.Fatalf("err = %v", err)
	}
	var me *SchemaMismatchError
	if !errors.As(err, &me) || me.Version.Major != 5 || me.Supported != SchemaMajor {
		t.Fatalf("err = %#v", err)
	}
}
