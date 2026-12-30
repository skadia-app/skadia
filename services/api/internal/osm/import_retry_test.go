package osm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

type attemptProgress struct {
	processPhaseRecorder
	values []int64
}

func (r *attemptProgress) SetProgress(v int64) { r.values = append(r.values, v) }

func limitedImporter(t *testing.T, script string) string {
	t.Helper()
	if !canLimitData() {
		osmtest.SkipOrFail(t, "requires enforced RLIMIT_DATA and prlimit")
	}
	limiter, err := exec.LookPath("prlimit")
	if err != nil {
		t.Fatal(err)
	}
	dir := installImportCommand(t, script)
	if err := os.Symlink(limiter, filepath.Join(dir, "prlimit")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATTEMPTS", filepath.Join(dir, "attempts"))
	return dir
}

func TestImportDataLimitRetry(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires python3")
	}
	t.Setenv("PYTHON", python)
	dir := limitedImporter(t, `echo "$*" >>"$ATTEMPTS"
case " $* " in
  *" --slim "*) printf 'Way(2k)\n'; exit 0 ;;
esac
exec "$PYTHON" -c '
import resource, sys
assert resource.getrlimit(resource.RLIMIT_DATA) == (33554432, 33554432)
print("Node(1k)")
try:
    bytearray(64 * 1024**2)
except MemoryError:
    print("Cannot allocate memory")
    print("later diagnostic\n" * 8)
    sys.exit(1)
sys.exit(2)'
`)
	ctx := t.Context()
	p := Pipeline{Pool: testdb.Open(t), DataDir: dir}
	const id = "retry"
	const schema = "staging_retry"
	t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), id) })
	if _, err := p.Pool.Exec(ctx, "CREATE SCHEMA staging_retry; CREATE TABLE staging_retry.partial(id int)"); err != nil {
		t.Fatal(err)
	}
	progress := &attemptProgress{}
	r := &capturingReporter{PhaseReporter: progress}
	before := time.Now()
	var reads []string
	cfg := PipelineConfig{RecordRead: func(read ImportRead, active bool) error {
		reads = append(reads, read.Reason)
		if active != (len(reads) == 1) {
			t.Fatalf("unexpected memory window: %v, active=%v", reads, active)
		}
		return nil
	}}
	plan := importMemory{dataLimit: 32 * mib, cacheMB: 256, read: ImportRead{Reason: ReadMemory}}
	started, ok := p.runStagingPlan(ctx, id, cfg, schema, "raw.pbf", "import.lua", plan, r)
	if !slices.Equal(reads, []string{ReadMemory, ReadMemory, ReadMemoryRetry}) {
		t.Fatalf("read transitions: %v", reads)
	}
	if !ok || r.failed || started.Before(before) || !slices.Equal(progress.values, []int64{1000, 0, 2000}) {
		t.Fatalf("ok=%v progress=%v failure=%+v", ok, progress.values, r)
	}
	data, err := os.ReadFile(os.Getenv("ATTEMPTS"))
	attempts := strings.Split(strings.TrimSpace(string(data)), "\n")
	if err != nil || len(attempts) != 2 || strings.Contains(attempts[0], "--slim") || !strings.Contains(attempts[1], "--slim --drop --cache 256") {
		t.Fatalf("attempts=%q err=%v", attempts, err)
	}
	var clean bool
	if err := p.Pool.QueryRow(ctx, `SELECT to_regnamespace('staging_retry') IS NOT NULL AND to_regclass('staging_retry.partial') IS NULL`).Scan(&clean); err != nil || !clean {
		t.Fatalf("clean staging=%v err=%v", clean, err)
	}
}

// The retry plans again from the memory available by then. With less than
// 1 GiB it reads through the database with the smallest cache, whatever the
// first attempt was planned with and whether or not the container limit is
// known.
func TestImportRetryUnderLowMemory(t *testing.T) {
	for name, cgroup := range map[string]string{"known limit": "", "unknown limit": "1:memory:/pod/api"} {
		t.Run(name, func(t *testing.T) {
			dir := limitedImporter(t, `echo "$*" >>"$ATTEMPTS"
case " $* " in *" --slim "*) exit 0 ;; esac
echo 'std::bad_alloc' >&2
exit 1`)
			// A sparse file: by its size alone the cache would be 2048 MiB.
			source := filepath.Join(dir, "raw.pbf")
			if err := os.WriteFile(source, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(source, gib); err != nil {
				t.Fatal(err)
			}
			dataDir, unchanged := foreignData(t)
			p := Pipeline{Pool: testdb.Open(t), DataDir: dataDir, memoryRoot: fstest.MapFS{
				"proc/meminfo":     {Data: []byte("MemAvailable: 524288 kB\n")},
				"proc/self/cgroup": {Data: []byte(cgroup)},
			}}
			t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), "retry") })
			var reads []string
			cfg := PipelineConfig{RecordRead: func(read ImportRead, _ bool) error {
				reads = append(reads, read.Reason)
				return nil
			}}
			r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
			plan := importMemory{dataLimit: 64 * mib, cacheMB: 512, read: ImportRead{Reason: ReadMemory}}
			if _, ok := p.runStagingPlan(t.Context(), "retry", cfg, "staging_retry", source, "import.lua", plan, r); !ok {
				t.Fatalf("import failed: %+v", r)
			}
			if !slices.Equal(reads, []string{ReadMemory, ReadMemory, ReadMemoryRetry}) {
				t.Fatalf("read transitions: %v", reads)
			}
			data, err := os.ReadFile(os.Getenv("ATTEMPTS"))
			attempts := strings.Split(strings.TrimSpace(string(data)), "\n")
			if err != nil || len(attempts) != 2 || strings.Contains(attempts[0], "--slim") ||
				!strings.HasSuffix(attempts[1], " --slim --drop --cache 256 "+source) {
				t.Fatalf("attempts=%q err=%v", attempts, err)
			}
			unchanged()
		})
	}
}

func TestImportRetrySignalsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		retry        bool
	}{
		{"killed", "kill -KILL $$", true},
		{"aborted", "ulimit -c 0; kill -ABRT $$", true},
		{"terminated", "kill -TERM $$", false},
		{"connection", "echo 'server closed the connection unexpectedly'; exit 1", false},
		{"disk", "echo 'No space left on device' >&2; exit 1", false},
		{"signal after diagnostic", "ulimit -c 0; echo 'No space left on device' >&2; kill -ABRT $$", true},
		{"bad file", "echo 'invalid PBF'; exit 1", false},
		{"database", "echo 'ERROR: Database error: ERROR:  out of memory'; exit 1", false},
		{"database detail", "echo 'ERROR: Database error:'; echo 'DETAIL:  out of memory'; exit 1", false},
		{"database context", "echo 'COPY failed: ERROR:  failed'; echo 'CONTEXT:  PL/pgSQL function'; echo '  out of memory'; exit 1", false},
		{"after database error", "echo 'ERROR: Database error:'; echo 'DETAIL:  failed'; echo 'ERROR:  std::bad_alloc'; exit 1", true},
		{"ambiguous detail", "echo 'DETAIL:  out of memory'; exit 1", true},
		{"copy", "echo 'COPY failed: ERROR:  out of memory'; exit 1", false},
		{"allocation", "echo 'std::bad_alloc' >&2; exit 1", true},
		{"unknown source", "echo 'ERROR: Out of memory'; exit 1", true},
		{"shortage", "echo 'NOT ENOUGH MEMORY'; exit 1", true},
		{"success", "echo 'not enough memory'; exit 0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := limitedImporter(t, tc.script)
			p := Pipeline{DataDir: dir}
			result := p.importAttempt(t.Context(), "staging_retry", "raw.pbf", "import.lua", os.Environ(), importMemory{dataLimit: 64 * mib}, &processPhaseRecorder{}, nil)
			if tc.name == "signal after diagnostic" && result.retryReason() != ReadProcessRetry {
				t.Fatal("signal alone must not claim memory exhaustion")
			}
			if result.retryable() != tc.retry || result.startFailed {
				t.Fatalf("result %+v, want retry=%v", result, tc.retry)
			}
		})
	}
}

func TestImportMissingExecutable(t *testing.T) {
	dir := limitedImporter(t, "exit 0")
	if err := os.Remove(filepath.Join(dir, "osm2pgsql")); err != nil {
		t.Fatal(err)
	}
	p := Pipeline{DataDir: dir}
	result := p.importAttempt(t.Context(), "staging_retry", "raw.pbf", "import.lua", os.Environ(), importMemory{dataLimit: 64 * mib}, nopProgress{}, nil)
	if result.err == nil || result.retryable() {
		t.Fatalf("missing executable: %+v", result)
	}
}

func TestImportCancellationWinsOverMemory(t *testing.T) {
	dir := limitedImporter(t, `echo started >>"$ATTEMPTS"
trap 'kill -KILL $$' TERM
echo 'Node(1k) bad_alloc' >&2
while :; do :; done`)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &capturingReporter{PhaseReporter: &cancellingImportProgress{cancel: cancel}}
	p := Pipeline{DataDir: dir}
	_, ok := p.runStagingPlan(ctx, "retry", PipelineConfig{}, "staging_retry", "raw.pbf", "import.lua", importMemory{dataLimit: 64 * mib}, r)
	data, err := os.ReadFile(os.Getenv("ATTEMPTS"))
	if ok || !errors.Is(r.err(ctx), context.Canceled) || err != nil || string(data) != "started\n" || r.params["error"] != context.Canceled.Error() {
		t.Fatalf("ok=%v err=%v attempts=%q failure=%+v", ok, err, data, r)
	}
}

func TestImportMissingLimiterUsesSlim(t *testing.T) {
	dir := installImportCommand(t, `case " $* " in *" --slim --drop --cache 256 "*) exit 0 ;; *) exit 1 ;; esac`)
	p := Pipeline{DataDir: dir}
	var reason string
	cfg := PipelineConfig{RecordRead: func(read ImportRead, _ bool) error {
		reason = read.Reason
		return nil
	}}
	_, ok := p.runStagingPlan(t.Context(), "retry", cfg, "staging_retry", "raw.pbf", "import.lua", importMemory{dataLimit: gib, cacheMB: 256}, nopProgress{})
	if !ok || reason != ReadLimitUnavailable {
		t.Fatal("missing limiter did not select database storage")
	}
}

func TestImportOversizedDiagnostic(t *testing.T) {
	var r importResult
	r.readOutput(strings.NewReader(strings.Repeat("x", (64<<10)-3)+"out of memory\n"), func(int64) {})
	if !r.memoryFailure {
		t.Fatal("lost memory diagnostic across read boundary")
	}
}

func TestImportClearsInterruptedStaging(t *testing.T) {
	p := Pipeline{Pool: testdb.Open(t)}
	ctx := t.Context()
	const id = "interrupted"
	const schema = "staging_interrupted"
	t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), id) })
	if _, err := p.Pool.Exec(ctx, `CREATE SCHEMA staging_interrupted; CREATE TABLE staging_interrupted.partial(id int)`); err != nil {
		t.Fatal(err)
	}
	if !p.prepareStaging(ctx, id, schema, nopProgress{}) {
		t.Fatal("could not initialize staging")
	}
	var fresh bool
	if err := p.Pool.QueryRow(ctx, `SELECT to_regnamespace('staging_interrupted') IS NOT NULL AND to_regclass('staging_interrupted.partial') IS NULL`).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("new staging schema=%v err=%v", fresh, err)
	}
}

func TestImportDoesNotRetrySlimFailure(t *testing.T) {
	dir := limitedImporter(t, `echo started >> "$ATTEMPTS"
echo 'bad_alloc' >&2
exit 1`)
	p := Pipeline{Pool: testdb.Open(t), DataDir: dir}
	t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), "retry") })
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, ok := p.runStagingPlan(ctx, "retry", PipelineConfig{}, "staging_retry", "raw.pbf", "import.lua", importMemory{dataLimit: 64 * mib}, r)
	data, err := os.ReadFile(os.Getenv("ATTEMPTS"))
	if ok || !r.failed || r.code != "osm.import.osm2pgsql_failed" || ctx.Err() != nil || err != nil || string(data) != "started\nstarted\n" {
		t.Fatalf("ok=%v err=%v attempts=%q failure=%+v", ok, err, data, r)
	}
}

func TestImportInterruptedUsesDatabaseDespiteBudget(t *testing.T) {
	dir := limitedImporter(t, `echo "$*" >>"$ATTEMPTS"`)
	p := Pipeline{DataDir: dir}
	plan := planImport(gib, 12*gib, gib, 10*gib)
	// The same input on a worker with enough visible memory formerly
	// repeated the in-memory read on every manual retry.
	for _, interrupted := range []bool{false, true} {
		var window []bool
		reason := ReadMemory
		want := []bool{true, false}
		if interrupted {
			reason = ReadInterrupted
			want = []bool{false}
		}
		cfg := PipelineConfig{MemoryInterrupted: interrupted, RecordRead: func(read ImportRead, active bool) error {
			if read.Reason != reason {
				t.Errorf("read reason %q, want %q", read.Reason, reason)
			}
			window = append(window, active)
			return nil
		}}
		if _, ok := p.runStagingPlan(t.Context(), "retry", cfg, "staging_retry", "raw.pbf", "import.lua", plan, nopProgress{}); !ok {
			t.Fatal("import failed")
		}
		// Publication may start immediately after staging returns.
		if !slices.Equal(window, want) {
			t.Fatalf("read window before publication: %v, want %v", window, want)
		}
	}
	data, err := os.ReadFile(os.Getenv("ATTEMPTS"))
	attempts := strings.Split(strings.TrimSpace(string(data)), "\n")
	if err != nil || len(attempts) != 2 || strings.Contains(attempts[0], "--slim") || !strings.Contains(attempts[1], "--slim --drop --cache 2048") {
		t.Fatalf("want memory, then database under the same budget: %q, err=%v", attempts, err)
	}
}

func TestImportRequiresRecordedPathBeforeLaunch(t *testing.T) {
	dir := limitedImporter(t, `echo started >>"$ATTEMPTS"`)
	p := Pipeline{DataDir: dir}
	cfg := PipelineConfig{RecordRead: func(read ImportRead, active bool) error {
		if !active || read.Reason != ReadMemory {
			t.Fatalf("before launch: %+v active=%v", read, active)
		}
		return errors.New("area no longer owned")
	}}
	_, ok := p.runStagingPlan(t.Context(), "retry", cfg, "staging_retry", "raw.pbf", "import.lua", planImport(gib, 12*gib, gib, 10*gib), nopProgress{})
	if _, err := os.Stat(os.Getenv("ATTEMPTS")); ok || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("importer started despite recording failure: ok=%v err=%v", ok, err)
	}
}
