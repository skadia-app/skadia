package osm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type processPhaseRecorder struct{}

func (*processPhaseRecorder) SetPhase(string)   {}
func (*processPhaseRecorder) SetProgress(int64) {}
func (*processPhaseRecorder) SetTotal(int64)    {}

func TestOSM2PGSQLArgs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cache int
		flags []string
	}{
		{"memory", 512, []string{"--cache", "512"}},
		{"flat nodes", 0, []string{"--flat-nodes", "nodes.bin", "--cache", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := []string{"--database", "test-database", "--output=flex", "--style", "import.lua",
				"--schema=staging_area", "--middle-schema=staging_area", "--slim", "--drop"}
			want = append(want, tc.flags...)
			want = append(want, "area.pbf")
			got := osm2pgsqlArgs("test-database", "import.lua", "staging_area", "area.pbf", "nodes.bin", tc.cache)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("args = %q, want %q", got, want)
			}
		})
	}
}

func TestRunStagingImportCommandAndCleanup(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			dir := t.TempDir()
			flatPath := filepath.Join(dir, "flat-nodes.bin")
			argsPath := filepath.Join(dir, "args")
			envPath := filepath.Join(dir, "env")
			t.Setenv("PATH", dir)
			t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
			t.Setenv("PGOPTIONS", "-c work_mem=7MB")
			t.Setenv("SKADIA_IMPORT_PEAKS", "0")
			t.Setenv("SKADIA_IMPORT_WAYS", "0")
			t.Setenv("TEST_FLAT_PATH", flatPath)
			t.Setenv("TEST_ARGS_PATH", argsPath)
			t.Setenv("TEST_ENV_PATH", envPath)
			t.Setenv("TEST_IMPORT_FAIL", map[bool]string{false: "0", true: "1"}[fail])
			script := `#!/bin/sh
[ ! -e "$TEST_FLAT_PATH" ] || exit 9
printf '%s\n' "$@" > "$TEST_ARGS_PATH"
printf '%s\n' "$SKADIA_IMPORT_PEAKS" "$SKADIA_IMPORT_WAYS" "$PGOPTIONS" > "$TEST_ENV_PATH"
printf 'new nodes' > "$TEST_FLAT_PATH"
[ "$TEST_IMPORT_FAIL" != '1' ] || exit 3
`
			if err := os.WriteFile(filepath.Join(dir, "osm2pgsql"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(flatPath, []byte("stale nodes"), 0o600); err != nil {
				t.Fatal(err)
			}
			p := &Pipeline{DataDir: dir, DBURL: "test-database"}
			r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
			before := time.Now()
			started, ok := p.runStagingImport(context.Background(), "area", PipelineConfig{
				Categories: []string{"summits", "ways", "unknown"},
			}, "staging_area", "area.pbf", "import.lua", r)
			if ok == fail || started.Before(before) || started.After(time.Now()) {
				t.Fatalf("started=%v, ok=%v, fail=%v", started, ok, fail)
			}
			if fail {
				if !r.failed || r.code != "osm.import.osm2pgsql_failed" || r.params["staging_schema"] != "staging_area" {
					t.Fatalf("failure = %+v", r)
				}
				if got, err := os.ReadFile(flatPath); err != nil || string(got) != "new nodes" {
					t.Fatalf("failed import flat nodes = %q, %v", got, err)
				}
			} else if _, err := os.Stat(flatPath); !errors.Is(err, os.ErrNotExist) || r.failed {
				t.Fatalf("successful import cleanup: stat=%v, failure=%+v", err, r)
			}
			gotEnv, err := os.ReadFile(envPath)
			if err != nil || string(gotEnv) != "1\n1\n-c work_mem=7MB\n" {
				t.Fatalf("environment = %q, %v", gotEnv, err)
			}
			gotArgs, err := os.ReadFile(argsPath)
			if err != nil || !strings.HasPrefix(string(gotArgs), "--database\ntest-database\n--output=flex\n--style\nimport.lua\n--schema=staging_area\n--middle-schema=staging_area\n--slim\n--drop\n") || !strings.HasSuffix(string(gotArgs), "area.pbf\n") {
				t.Fatalf("command args = %q, %v", gotArgs, err)
			}
		})
	}
}

func TestRunStagingImportStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
	p := &Pipeline{DataDir: dir}
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	_, ok := p.runStagingImport(context.Background(), "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", r)
	if ok || !r.failed || r.code != "osm.import.osm2pgsql_start_failed" || r.params["region_id"] != "area" {
		t.Fatalf("ok=%v, failure=%+v", ok, r)
	}
}
