package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestServerTakeover also starts the previous version of the program with this
// variable and the name of this test. Rename them in two steps: the new name
// first has to be in the version before.
const settingChildEnv = "SKADIA_TEST_SETTING_CHILD"

// The setting alone decides how a server binds its work. Every change is a
// restart on the same database, which stays as it is, also on the way back.
func TestAccountModeSetting(t *testing.T) {
	if os.Getenv(settingChildEnv) == "1" {
		serveAccountChild(t, dbaccount.Off) // the configuration replaces the mode
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := filepath.Abs("../../../../config/badrouter")
	if err != nil {
		t.Fatal(err)
	}
	dsn, root, password := testdb.EmptyDSN(t), t.TempDir(), uuid.NewString()
	env := append(accountRestartEnvironment(t, root, dsn), "BADROUTER_PROFILE_DIR="+profiles, settingChildEnv+"=1", "LOG_LEVEL=info",
		"BOOTSTRAP_ADMIN_USER=test_first", "BOOTSTRAP_ADMIN_EMAIL=first@example.invalid", "BOOTSTRAP_ADMIN_PASSWORD="+password)
	owner, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	installed := func() []string {
		return slices.DeleteFunc(setupState(t, owner), func(line string) bool {
			return strings.HasPrefix(line, "setting ") || strings.HasPrefix(line, "account ") || strings.HasPrefix(line, "worker ")
		})
	}
	client := &http.Client{Timeout: 10 * time.Second}
	var want []string
	for _, value := range []string{"", "strict", "report", "off"} {
		process, base := startAccountRestartAPI(t, exe, root, accountRestartAddress(t), append(slices.Clone(env), "SKADIA_ACCOUNT_MODE="+value), "-test.run=^TestAccountModeSetting$")
		accountRestartRequest(t, client, base, http.MethodPost, "/api/v1/auth/login", "", map[string]string{"email": "first@example.invalid", "password": password}, http.StatusOK)
		process.stop(t)
		log, line := string(process.output.data[:process.output.size]), `"msg":"database work is bound to accounts and purposes"`
		if bound := value == "strict" || value == "report"; strings.Contains(log, line+`,"mode":"`+value+`"`) != bound || strings.Contains(log, line) != bound {
			t.Errorf("mode %q: the log names another mode", value)
		}
		if want == nil {
			want = installed()
		} else if got := installed(); !slices.Equal(got, want) {
			t.Errorf("mode %q changed the installation", value)
		}
	}
	if reports, err := os.ReadFile(filepath.Join(root, "identity-reports")); err != nil || len(reports) > 0 {
		t.Errorf("identity reports: %s, %v", reports, err)
	}

	// refused starts a server that has to end by itself and returns its log.
	refused := func(value string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestAccountModeSetting$")
		cmd.Dir, cmd.Env = root, append(slices.Clone(env), "SKADIA_ACCOUNT_MODE="+value, "LISTEN_ADDR="+accountRestartAddress(t))
		timer := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
		defer timer.Stop()
		output, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("mode %q: the server ended with %v", value, err)
		}
		return string(output)
	}
	requireText := func(text string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("the log does not contain %q", part)
			}
		}
	}
	requireText(refused("on"), "SKADIA_ACCOUNT_MODE must be 'off', 'report', or 'strict'")
	if _, err := owner.Exec(t.Context(), "CREATE TABLE synthetic_extra(id int)"); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"report", "strict"} {
		requireText(refused(value), "synthetic_extra is not registered", "Register a class", "start with SKADIA_ACCOUNT_MODE=off")
	}
	process, _ := startAccountRestartAPI(t, exe, root, accountRestartAddress(t), append(slices.Clone(env), "SKADIA_ACCOUNT_MODE=off"), "-test.run=^TestAccountModeSetting$")
	process.stop(t)
}
