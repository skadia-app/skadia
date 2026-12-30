package osm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

type processPhaseRecorder struct{}

func (*processPhaseRecorder) SetPhase(string)   {}
func (*processPhaseRecorder) SetProgress(int64) {}
func (*processPhaseRecorder) SetTotal(int64)    {}

func TestOSM2PGSQLArgs(t *testing.T) {
	base := []string{"--database", "test-database", "--output=flex", "--style", "import.lua", "--schema=staging_area"}
	for _, tc := range []struct {
		name string
		plan importMemory
		want []string
	}{
		{"database", importMemory{cacheMB: 512}, []string{"--middle-schema=staging_area", "--slim", "--drop", "--cache", "512", "area.pbf"}},
		{"memory", importMemory{dataLimit: gib, cacheMB: 512}, []string{"area.pbf"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := osm2pgsqlArgs("test-database", "import.lua", "staging_area", "area.pbf", tc.plan)
			if want := append(slices.Clone(base), tc.want...); !slices.Equal(got, want) {
				t.Fatalf("args = %q, want %q", got, want)
			}
		})
	}
}

// databaseCommand is what the fixture importer records, one argument a line,
// for a database-backed read with the smallest cache.
const databaseCommand = "--database\ntest-database\n--output=flex\n--style\nimport.lua\n--schema=staging_area\n" +
	"--middle-schema=staging_area\n--slim\n--drop\n--cache\n256\narea.pbf\n"

// foreignData returns a data directory holding files this import does not
// own, among them the workspace of an import that was killed, and a check
// that nothing in it was added, changed or removed.
func foreignData(t *testing.T) (string, func()) {
	t.Helper()
	dir := t.TempDir()
	stale := filepath.Join(dir, ".osm-import-1234")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "flat-nodes.bin"):   "another import owns this file",
		filepath.Join(stale, "flat-nodes.bin"): "left behind by a killed import",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := dataTree(t, dir)
	return dir, func() {
		t.Helper()
		if got := dataTree(t, dir); !maps.Equal(got, want) {
			t.Errorf("data directory changed: %q, want %q", got, want)
		}
	}
}

// dataTree maps every path below dir to its content, a directory to "".
func dataTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			tree[path+"/"] = ""
			return err
		}
		data, err := os.ReadFile(path)
		tree[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestRunStagingImportCommand(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			dir := t.TempDir()
			argsPath := filepath.Join(dir, "args")
			envPath := filepath.Join(dir, "env")
			t.Setenv("PATH", dir)
			t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
			t.Setenv("PGOPTIONS", "-c work_mem=7MB")
			t.Setenv("SKADIA_IMPORT_PEAKS", "0")
			t.Setenv("SKADIA_IMPORT_WAYS", "0")
			t.Setenv("TEST_ARGS_PATH", argsPath)
			t.Setenv("TEST_ENV_PATH", envPath)
			t.Setenv("TEST_IMPORT_FAIL", map[bool]string{false: "0", true: "1"}[fail])
			script := `#!/bin/sh
printf '%s\n' "$@" > "$TEST_ARGS_PATH"
printf '%s\n' "$SKADIA_IMPORT_PEAKS" "$SKADIA_IMPORT_WAYS" "$PGOPTIONS" > "$TEST_ENV_PATH"
[ "$TEST_IMPORT_FAIL" != '1' ] || exit 3
`
			if err := os.WriteFile(filepath.Join(dir, "osm2pgsql"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			dataDir, unchanged := foreignData(t)
			p := &Pipeline{DataDir: dataDir, DBURL: "test-database"}
			r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
			before := time.Now()
			started, ok := p.runStagingPlan(context.Background(), "area", PipelineConfig{
				Categories: []string{"summits", "ways", "unknown"},
			}, "staging_area", "area.pbf", "import.lua", importMemory{cacheMB: 256}, r)
			if ok == fail || started.Before(before) || started.After(time.Now()) {
				t.Fatalf("started=%v, ok=%v, fail=%v", started, ok, fail)
			}
			if fail {
				if !r.failed || r.code != "osm.import.osm2pgsql_failed" || r.params["staging_schema"] != "staging_area" {
					t.Fatalf("failure = %+v", r)
				}
			} else if r.failed {
				t.Fatalf("successful import reported failure: %+v", r)
			}
			unchanged()
			gotEnv, err := os.ReadFile(envPath)
			if err != nil || string(gotEnv) != "1\n1\n-c work_mem=7MB\n" {
				t.Fatalf("environment = %q, %v", gotEnv, err)
			}
			gotArgs, err := os.ReadFile(argsPath)
			if err != nil || string(gotArgs) != databaseCommand {
				t.Fatalf("command args = %q, %v", gotArgs, err)
			}
		})
	}
}

func TestRunStagingImportStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
	dataDir, unchanged := foreignData(t)
	p := &Pipeline{DataDir: dataDir}
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	_, ok := p.runStagingImport(context.Background(), "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", r)
	if ok || !r.failed || r.code != "osm.import.osm2pgsql_start_failed" || r.params["region_id"] != "area" {
		t.Fatalf("ok=%v, failure=%+v", ok, r)
	}
	unchanged()
}

type gatedImportProgress struct {
	processPhaseRecorder
	entered chan struct{}
	release chan struct{}
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	values  []int64
}

func (r *gatedImportProgress) SetProgress(value int64) {
	r.once.Do(func() {
		close(r.entered)
		<-r.release
		close(r.done)
	})
	r.mu.Lock()
	r.values = append(r.values, value)
	r.mu.Unlock()
}

func installImportCommand(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
	if err := os.WriteFile(filepath.Join(dir, "osm2pgsql"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunStagingImportWaitsForProgress(t *testing.T) {
	for _, exitCode := range []int{0, 3} {
		t.Run(fmt.Sprintf("exit_%d", exitCode), func(t *testing.T) {
			dir := installImportCommand(t, fmt.Sprintf("printf 'Node(1k)\\nfinal diagnostic' >&2\nexit %d\n", exitCode))
			phase := &gatedImportProgress{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
			r := &capturingReporter{PhaseReporter: phase}
			p := &Pipeline{DataDir: dir}
			returned := make(chan bool, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			go func() {
				_, ok := p.runStagingImport(ctx, "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", r)
				returned <- ok
			}()
			select {
			case <-phase.entered:
			case <-ctx.Done():
				close(phase.release)
				t.Fatal("progress callback was not reached")
			}
			var early bool
			var ok bool
			select {
			case ok = <-returned:
				early = true
			case <-time.After(250 * time.Millisecond):
			}
			close(phase.release)
			if !early {
				select {
				case ok = <-returned:
				case <-ctx.Done():
					t.Fatal("import did not finish after releasing progress")
				}
			}
			<-phase.done
			if early {
				t.Fatal("import returned while its progress callback was still running")
			}
			if ok != (exitCode == 0) {
				t.Fatalf("ok = %v for exit %d", ok, exitCode)
			}
			if exitCode != 0 && r.params["last_output"] != "Node(1k)\nfinal diagnostic" {
				t.Fatalf("last output = %q", r.params["last_output"])
			}
		})
	}
}

// Progress persistence can take longer than the subprocess pipe deadline. Its
// latency must not turn a successfully exited import into a failed import.
func TestRunStagingImportSlowProgressDoesNotFailSuccessfulProcess(t *testing.T) {
	dir := installImportCommand(t, `printf '%s' "$$" > "$TEST_CHILD_PID"
printf 'Node(1k)\n' >&2
IFS= read -r release < "$TEST_IMPORT_RELEASE"
printf 'Node(2k)\nWay(3k)\nfinal diagnostic' >&2
`)
	pidFile := filepath.Join(dir, "child-pid")
	t.Setenv("TEST_CHILD_PID", pidFile)
	gatePath := filepath.Join(dir, "release")
	t.Setenv("TEST_IMPORT_RELEASE", gatePath)
	if err := syscall.Mkfifo(gatePath, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(gatePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	phase := &gatedImportProgress{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	release := sync.OnceFunc(func() { close(phase.release) })
	r := &capturingReporter{PhaseReporter: phase}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	closed := make(chan struct{})
	returned := make(chan bool, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result := runImporter(extproc.Command(ctx, "osm2pgsql"), r, func() { close(closed) })
		returned <- result.err == nil
	}()
	t.Cleanup(func() {
		release()
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("import did not stop during test cleanup")
		}
	})
	select {
	case <-phase.entered:
	case <-ctx.Done():
		t.Fatal("progress callback was not reached")
	}
	// Force a separate write after the scanner has entered the blocked callback.
	if _, err := gate.WriteString("continue\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	// Once Wait has reaped the process, its pipe deadline is running. Polling
	// the owned child avoids assuming how quickly a loaded host schedules it.
	for {
		_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("synthetic import did not exit while progress was blocked")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case <-returned:
		t.Fatal("import returned before its progress callback finished")
	case <-ctx.Done():
		t.Fatal("timed out while holding progress callback")
	case <-time.After(extproc.WaitDelay + time.Second):
	}
	select {
	case <-closed:
	default:
		t.Fatal("memory read still marked active after the process exited")
	}
	release()
	select {
	case ok := <-returned:
		if !ok || r.failed {
			t.Fatalf("slow progress rejected successful import: ok=%v, error=%v, output=%v", ok, r.params["error"], r.params["last_output"])
		}
	case <-ctx.Done():
		t.Fatal("import did not finish after releasing progress")
	}
	phase.mu.Lock()
	defer phase.mu.Unlock()
	if len(phase.values) < 2 || phase.values[0] != 1000 || phase.values[len(phase.values)-1] != 3000 {
		t.Fatalf("progress lost first or final value: %v", phase.values)
	}
}

func TestRunStagingImportCapturesLastFiveLines(t *testing.T) {
	dir := installImportCommand(t, "printf 'one\\ntwo\\nthree\\nfour\\nfive\\nsix\\nseven' >&2\nexit 3\n")
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	_, ok := (&Pipeline{DataDir: dir}).runStagingImport(context.Background(), "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", r)
	if ok || r.params["last_output"] != "three\nfour\nfive\nsix\nseven" {
		t.Fatalf("ok = %v, last output = %q", ok, r.params["last_output"])
	}
}

func TestRunStagingImportDrainsOversizedStderr(t *testing.T) {
	dir := installImportCommand(t, "while IFS= read -r line; do printf '%s\\n' \"$line\" >&2; done < \"$TEST_IMPORT_OUTPUT\"\n")
	output := filepath.Join(dir, "output")
	if err := os.WriteFile(output, []byte(strings.Repeat("x", 2*1024*1024)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_IMPORT_OUTPUT", output)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	_, ok := (&Pipeline{DataDir: dir}).runStagingImport(ctx, "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", r)
	if !ok || ctx.Err() != nil {
		t.Fatalf("oversized stderr stalled import: ok=%v, context=%v", ok, ctx.Err())
	}
}

// A descendant may keep stderr open after its leader exits. Waiting for the
// scanner before Wait would bypass the subprocess pipe deadline and hang here.
func TestRunStagingImportBoundsInheritedStderr(t *testing.T) {
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	installImportCommand(t, `"$TEST_SLEEP" "$TEST_SLEEP_SECONDS" &
printf 'final diagnostic' >&2
`)
	t.Setenv("TEST_SLEEP", sleepPath)
	// Let the synthetic child expire on its own; its numeric PID is not
	// safe to signal after the command has returned.
	t.Setenv("TEST_SLEEP_SECONDS", strconv.FormatInt(int64((extproc.WaitDelay+10*time.Second)/time.Second), 10))
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dataDir, unchanged := foreignData(t)
	start := time.Now()
	_, ok := (&Pipeline{DataDir: dataDir}).runStagingPlan(ctx, "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", importMemory{cacheMB: 256}, r)
	unchanged()
	if ok || r.params["error"] != exec.ErrWaitDelay.Error() || r.params["last_output"] != "final diagnostic" {
		t.Fatalf("ok=%v, error=%v, output=%v", ok, r.params["error"], r.params["last_output"])
	}
	if elapsed := time.Since(start); elapsed < extproc.WaitDelay || elapsed > extproc.WaitDelay+5*time.Second {
		t.Fatalf("inherited stderr deadline took %s", elapsed)
	}
}

type cancellingImportProgress struct {
	processPhaseRecorder
	cancel context.CancelFunc
}

func (r *cancellingImportProgress) SetProgress(int64) { r.cancel() }

func TestRunStagingImportCancellationStopsProcessGroup(t *testing.T) {
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	dir := installImportCommand(t, `trap '' TERM
"$TEST_SLEEP" 30 &
printf '%s' "$!" > "$TEST_CHILD_PID"
printf 'Node(1k)\n' >&2
wait
`)
	t.Setenv("TEST_SLEEP", sleepPath)
	pidFile := filepath.Join(dir, "child-pid")
	t.Setenv("TEST_CHILD_PID", pidFile)
	deadline, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	r := &capturingReporter{PhaseReporter: &cancellingImportProgress{cancel: cancel}}
	dataDir, unchanged := foreignData(t)
	start := time.Now()
	_, ok := (&Pipeline{DataDir: dataDir}).runStagingPlan(ctx, "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", importMemory{cacheMB: 256}, r)
	unchanged()
	if ok || ctx.Err() != context.Canceled || deadline.Err() != nil || !r.failed {
		t.Fatalf("cancellation: ok=%v, context=%v, fallback=%v, failed=%v", ok, ctx.Err(), deadline.Err(), r.failed)
	}
	if elapsed := time.Since(start); elapsed > extproc.WaitDelay+5*time.Second {
		t.Fatalf("cancellation took %s", elapsed)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid fixture child PID %q: %v", data, err)
	}
	// SIGKILL delivery can outlast the leader's Wait. An unreaped zombie
	// can remain visible indefinitely under a PID 1 that does not reap.
	statPath := fmt.Sprintf("/proc/%d/stat", pid)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	exited := time.NewTimer(2 * time.Second)
	defer exited.Stop()
	for {
		stat, err := os.ReadFile(statPath)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		// The command name may contain spaces and parentheses. The state
		// is the single-character field after its final closing parenthesis.
		line := string(stat)
		end := strings.LastIndexByte(line, ')')
		if !strings.HasPrefix(line, fmt.Sprintf("%d (", pid)) || end < 0 || len(line) < end+4 || line[end+1] != ' ' || line[end+3] != ' ' {
			t.Fatalf("malformed fixture child status: %q", stat)
		}
		state := line[end+2]
		if state == 'Z' || state == 'X' {
			return
		}
		select {
		case <-poll.C:
		case <-exited.C:
			t.Fatalf("descendant still running after cancelled import returned (state %q)", state)
		}
	}
}

// Less than 1 GiB of available memory reads through the database with the
// smallest cache, whether or not the container limit is known. The data
// directory is not needed for it.
func TestRunStagingPlanLowMemory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		group int64
	}{
		{"known limit", 8 * gib},
		{"unknown limit", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := installImportCommand(t, "printf '%s\\n' \"$@\" > \"$TEST_ARGS_PATH\"\n")
			argsPath := filepath.Join(dir, "args")
			t.Setenv("TEST_ARGS_PATH", argsPath)
			absentDir := filepath.Join(dir, "not-created")
			plan := planImport(gib, gib-1, gib, tc.group)
			r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
			_, ok := (&Pipeline{DataDir: absentDir, DBURL: "test-database"}).runStagingPlan(context.Background(), "area", PipelineConfig{}, "staging_area", "area.pbf", "import.lua", plan, r)
			if !ok {
				t.Fatalf("import failed: %+v", r)
			}
			gotArgs, err := os.ReadFile(argsPath)
			if err != nil || string(gotArgs) != databaseCommand {
				t.Fatalf("command args = %q, %v", gotArgs, err)
			}
			if _, err := os.Stat(absentDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("import created the data directory: %v", err)
			}
		})
	}
}
