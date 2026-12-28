package publicerr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDatabaseDiagnostics(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	failure := &pgconn.PgError{Severity: "ERROR", Code: "22000", Message: "example detail"}
	for _, err := range []error{
		fmt.Errorf("save: %w", failure),
		errors.Join(errors.New("validation"), failure),
		errors.New("already formatted: " + failure.Error()),
		errors.New("receive message failed: read tcp: example detail"),
		errors.New("save: write failed: write tcp: example detail"),
		pgx.ScanArgError{Err: errors.New("example detail")},
	} {
		buf.Reset()
		if got := Text(err); got != neutral || !strings.Contains(buf.String(), "example detail") {
			t.Fatalf("text %q, log %q", got, buf.String())
		}
	}
	buf.Reset()
	for _, msg := range []string{
		"map tiles: read tcp: connection reset by peer", "mail: write tcp: broken pipe", "map cache write failed: read-only file system",
		"cancelled", "file_required", "artifact_store_unconfigured", "shadowfs_stream_export_unconfigured", "owner_not_permitted", "invalid rule reference: task_schedule",
	} {
		if Text(errors.New(msg)) != msg || *Stored(&msg) != msg {
			t.Fatal(msg)
		}
	}
	const summary = "giving up after 5 transient failures: "
	if got := *Stored(new(summary + failure.Error())); got != summary+neutral {
		t.Fatal(got)
	}
	if buf.Len() != 0 {
		t.Fatal("unexpected output while reading stored messages")
	}
}

func TestStoredJobMessages(t *testing.T) {
	raw, err := os.ReadFile("../../../../frontend/src/i18n/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var labels struct {
		Tasks struct{ SkipReasons map[string]string }
	}
	if err := json.Unmarshal(raw, &labels); err != nil || len(labels.Tasks.SkipReasons) == 0 {
		t.Fatal("missing skip reasons", err)
	}
	messages := []string{"[provider_disabled] Abgebrochen: Provider deaktiviert", "invalid params", "aborted: shutdown",
		"2/7 activities had errors", "multisport_recompute_failed", "2 user recalcs failed; first error: offline",
		"activity sample: load streams: file missing", "activity sample: derived recompute: unavailable",
		"giving up after 5 transient failures: offline", "unknown reason"}
	for reason := range labels.Tasks.SkipReasons {
		messages = append(messages, reason)
	}
	for _, msg := range messages {
		if got := *Stored(&msg); got != msg {
			t.Errorf("%q became %q", msg, got)
		}
	}
	for _, msg := range []string{
		"save: receive message failed: unexpected EOF", "write failed: write tcp: broken pipe",
		"ERROR: invalid input syntax for type integer (SQLSTATE 22P02)", "can't scan into dest[0]: cannot scan NULL into *string", "read: permission denied for table users", pgx.ErrNoRows.Error(),
	} {
		if got := *Stored(&msg); got != neutral {
			t.Errorf("unexpected text %q", got)
		}
	}
}
