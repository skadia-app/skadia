package osm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

func TestParseReplicationState(t *testing.T) {
	body := []byte("#Mon Dec 07 20:21:56 UTC 2026\nsequenceNumber=4758\ntimestamp=2026-12-07T20\\:21\\:56Z\n")
	st, err := parseReplicationState(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := time.Date(2026, 12, 7, 20, 21, 56, 0, time.UTC)
	if st.Sequence != 4758 || !st.Timestamp.Equal(want) {
		t.Fatalf("state = %+v", st)
	}
	if _, err := parseReplicationState([]byte("timestamp=2026-12-07T20\\:21\\:56Z\n")); err == nil {
		t.Fatal("want error without sequenceNumber")
	}
	st, err = parseReplicationState([]byte("sequenceNumber=5\n"))
	if err != nil || st.Sequence != 5 || !st.Timestamp.IsZero() {
		t.Fatalf("no timestamp: %+v %v", st, err)
	}
}

// replicationServer serves state.txt with seq and counts diff requests.
func replicationServer(t *testing.T, seq int) (*httptest.Server, *httpfetch.Client, *atomic.Int32) {
	t.Helper()
	var diffs atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) == "state.txt" {
			fmt.Fprintf(w, "sequenceNumber=%d\ntimestamp=2026-12-07T20\\:21\\:56Z\n", seq)
			return
		}
		diffs.Add(1)
		_, _ = io.WriteString(w, "diff")
	}))
	t.Cleanup(srv.Close)
	client := httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
		TLSConfig:    srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
	return srv, client, &diffs
}

func TestPatchPBFFromUpToDate(t *testing.T) {
	srv, client, diffs := replicationServer(t, 100)
	pbf := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	if err := os.WriteFile(pbf, []byte("pbf"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := PatchPBFFrom(context.Background(), client, pbf, srv.URL+"/updates", 100)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if res.Patched || res.Sequence != 100 || res.Timestamp.IsZero() {
		t.Fatalf("result = %+v", res)
	}
	if diffs.Load() != 0 {
		t.Fatalf("diffs requested: %d", diffs.Load())
	}
}

func TestPatchPBFFromTooOld(t *testing.T) {
	srv, client, diffs := replicationServer(t, 200)
	pbf := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	_, err := PatchPBFFrom(context.Background(), client, pbf, srv.URL+"/updates", 200-maxPatchDiffs-1)
	if !errors.Is(err, ErrTooOld) {
		t.Fatalf("err = %v, want ErrTooOld", err)
	}
	if diffs.Load() != 0 {
		t.Fatalf("diffs requested: %d", diffs.Load())
	}
}

// A server behind the stored sequence (a mirror briefly behind) leaves the
// file as it is: up to date at the stored sequence, without timestamp.
func TestPatchPBFFromServerBehindKeepsTheFile(t *testing.T) {
	srv, client, diffs := replicationServer(t, 99)
	pbf := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	if err := os.WriteFile(pbf, []byte("pbf"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := PatchPBFFrom(context.Background(), client, pbf, srv.URL+"/updates", 100)
	if err != nil || res.Patched || res.Sequence != 100 || !res.Timestamp.IsZero() {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if diffs.Load() != 0 {
		t.Fatalf("diffs requested: %d", diffs.Load())
	}
	if got, _ := os.ReadFile(pbf); string(got) != "pbf" {
		t.Fatalf("file changed: %q", got)
	}
}

func TestPatchPBFFromRefusesForeignReplicationHost(t *testing.T) {
	_, client, _ := replicationServer(t, 200)
	_, err := PatchPBFFrom(context.Background(), client, "/nonexistent.osm.pbf", "https://replication.invalid/updates", 199)
	if !errors.Is(err, httpfetch.ErrHostNotAllowed) {
		t.Fatalf("err = %v, want ErrHostNotAllowed", err)
	}
}

// The failure path leaves the original file untouched and no temp files.
// apply-changes fails on the fake diffs (or osmium is absent).
func TestPatchPBFFromFailureKeepsFile(t *testing.T) {
	srv, client, diffs := replicationServer(t, 103)
	dir := t.TempDir()
	pbf := filepath.Join(dir, "area-latest.osm.pbf")
	if err := os.WriteFile(pbf, []byte("not a real pbf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("osmium"); err != nil {
		t.Log("osmium not found; the apply step fails with a missing tool")
	}
	if _, err := PatchPBFFrom(context.Background(), client, pbf, srv.URL+"/updates", 100); err == nil {
		t.Fatal("want error for fake diffs")
	}
	if diffs.Load() != 3 {
		t.Fatalf("diffs requested = %d, want 3", diffs.Load())
	}
	got, _ := os.ReadFile(pbf)
	if string(got) != "not a real pbf" {
		t.Fatalf("original changed: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("leftover files: %v", names)
	}
}

func TestFormatSequence(t *testing.T) {
	if got := formatSequence(4722); got != "000/004/722" {
		t.Fatalf("formatSequence = %q", got)
	}
	if got := formatSequence(1_234_567); got != "001/234/567" {
		t.Fatalf("formatSequence = %q", got)
	}
}
