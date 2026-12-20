package osm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type sourcePhaseRecorder struct {
	phases   []string
	progress []int64
}

func (r *sourcePhaseRecorder) SetPhase(phase string)     { r.phases = append(r.phases, phase) }
func (r *sourcePhaseRecorder) SetProgress(current int64) { r.progress = append(r.progress, current) }
func (*sourcePhaseRecorder) SetTotal(int64)              {}

type sourceRoundTripper func(*http.Request) (*http.Response, error)

func (f sourceRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPrepareRegionSource(t *testing.T) {
	for _, tc := range []struct {
		name      string
		local     bool
		exists    bool
		stale     bool
		override  bool
		skipDisk  bool
		status    int
		wantFetch bool
		wantCode  string
	}{
		{name: "local file ignores age and disk check", local: true, exists: true, stale: true, override: true},
		{name: "missing local source", local: true, override: true, wantCode: CodeSourceMissing},
		{name: "fresh cache", exists: true},
		{name: "stale cache downloads", exists: true, stale: true, skipDisk: true, status: http.StatusOK, wantFetch: true},
		{name: "source override downloads", override: true, skipDisk: true, status: http.StatusOK, wantFetch: true},
		{name: "download error", skipDisk: true, status: http.StatusBadGateway, wantFetch: true, wantCode: "osm.import.download_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "area-latest.osm.pbf")
			config := PipelineConfig{LocalPBFOnly: tc.local, SkipDiskCheck: tc.skipDisk}
			if tc.override {
				path = filepath.Join(dir, "alternate.osm.pbf")
				config.SourcePath = path
			}
			if tc.exists {
				if err := os.WriteFile(path, []byte("cached"), 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.stale {
					old := time.Now().Add(-8 * 24 * time.Hour)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			ctx := context.Background()
			fetches := 0
			originalClient := http.DefaultClient
			t.Cleanup(func() { http.DefaultClient = originalClient })
			http.DefaultClient = &http.Client{Transport: sourceRoundTripper(func(req *http.Request) (*http.Response, error) {
				fetches++
				if req.Method != http.MethodGet || req.URL.String() != "https://example.invalid/area.pbf" || req.Context() != ctx {
					t.Fatalf("unexpected request: %v", req)
				}
				return &http.Response{StatusCode: tc.status, ContentLength: 10, Body: io.NopCloser(strings.NewReader("downloaded"))}, nil
			})}
			phases := &sourcePhaseRecorder{}
			reporter := &capturingReporter{PhaseReporter: phases}
			p := &Pipeline{DataDir: dir}
			got, ok := p.prepareRegionSource(ctx, Region{ID: "area", Label: "Area", URL: "https://example.invalid/area.pbf", SizeMB: 1 << 30}, config, reporter)
			if ok != (tc.wantCode == "") || reporter.code != tc.wantCode || reporter.failed != (tc.wantCode != "") {
				t.Fatalf("ok=%v, reporter=%+v", ok, reporter)
			}
			wantFetches := 0
			if tc.wantFetch {
				wantFetches = 1
			}
			if fetches != wantFetches || !reflect.DeepEqual(phases.phases, []string{"download"}) || len(phases.progress) == 0 || phases.progress[0] != 0 {
				t.Fatalf("fetches=%d, phases=%+v", fetches, phases)
			}
			if !ok {
				if got != "" || reporter.params["region_id"] != "area" {
					t.Fatalf("path=%q, params=%v", got, reporter.params)
				}
				return
			}
			wantContents := "cached"
			if tc.wantFetch {
				wantContents = "downloaded"
				if phases.progress[len(phases.progress)-1] != 10 {
					t.Fatalf("download progress=%v", phases.progress)
				}
			}
			contents, err := os.ReadFile(path)
			if got != path || err != nil || string(contents) != wantContents {
				t.Fatalf("path=%q, contents=%q, err=%v", got, contents, err)
			}
		})
	}
}

// A partial body must never become the reusable source, including on a retry.
func TestPrepareRegionSourceFailedDownloadKeepsCache(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing cache", true: "stale cache"}[cached], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "area-latest.osm.pbf")
			old := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Second)
			if cached {
				if err := os.WriteFile(path, []byte("valid cached source"), 0o640); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			originalClient := http.DefaultClient
			t.Cleanup(func() { http.DefaultClient = originalClient })
			fetches := 0
			http.DefaultClient = &http.Client{Transport: sourceRoundTripper(func(*http.Request) (*http.Response, error) {
				fetches++
				var body io.Reader = &partialSourceReader{}
				if fetches == 2 {
					body = strings.NewReader("complete source")
				}
				return &http.Response{StatusCode: http.StatusOK, ContentLength: 15, Body: io.NopCloser(body)}, nil
			})}
			p := &Pipeline{DataDir: dir}
			reg := Region{ID: "area", URL: "https://example.invalid/area.pbf"}
			config := PipelineConfig{SkipDiskCheck: true}
			r := &capturingReporter{PhaseReporter: &sourcePhaseRecorder{}}
			if _, ok := p.prepareRegionSource(context.Background(), reg, config, r); ok || r.code != "osm.import.download_failed" {
				t.Fatalf("failed download accepted: ok=%v reporter=%+v", ok, r)
			}
			if cached {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "valid cached source" {
					t.Fatalf("cache changed: %q, %v", data, err)
				}
				info, err := os.Stat(path)
				if err != nil || !info.ModTime().Equal(old) {
					t.Fatalf("cache age changed: %v, %v", info, err)
				}
			} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed download left reusable source: %v", err)
			}
			entries, err := os.ReadDir(dir)
			wantEntries := 0
			if cached {
				wantEntries = 1
			}
			if err != nil || len(entries) != wantEntries {
				t.Fatalf("temporary source left behind: %v, %v", entries, err)
			}
			r = &capturingReporter{PhaseReporter: &sourcePhaseRecorder{}}
			if _, ok := p.prepareRegionSource(context.Background(), reg, config, r); !ok {
				t.Fatalf("retry failed: %+v", r)
			}
			data, err := os.ReadFile(path)
			if fetches != 2 || err != nil || string(data) != "complete source" {
				t.Fatalf("retry did not replace source: fetches=%d data=%q err=%v", fetches, data, err)
			}
		})
	}
}

type partialSourceReader struct{}

func (*partialSourceReader) Read(p []byte) (int, error) {
	return copy(p, "partial"), io.ErrUnexpectedEOF
}

func TestDownloadWithProgressPublishesCompletedSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.pbf")
	if err := os.WriteFile(path, []byte("cached"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	originalClient := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = originalClient })
	http.DefaultClient = &http.Client{Transport: sourceRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 10, Body: io.NopCloser(strings.NewReader("downloaded"))}, nil
	})}
	updates := 0
	err := downloadWithProgress(context.Background(), "https://example.invalid/source.pbf", path, func(downloaded, total int64) {
		updates++
		data, err := os.ReadFile(path)
		want := "cached"
		if updates == 2 {
			want = "downloaded"
		}
		if err != nil || string(data) != want {
			t.Errorf("progress %d: visible source=%q, want %q, err=%v", updates, data, want, err)
		}
		if downloaded != 10 || total != 10 {
			t.Errorf("progress=%d/%d", downloaded, total)
		}
	})
	if err != nil || updates != 2 {
		t.Fatalf("download err=%v, updates=%d", err, updates)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("source permissions changed: %v, %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary source left behind: %v, %v", entries, err)
	}
}

func TestDownloadWithProgressRenameFailureRemovesTemporarySource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.pbf")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	originalClient := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = originalClient })
	http.DefaultClient = &http.Client{Transport: sourceRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 10, Body: io.NopCloser(strings.NewReader("downloaded"))}, nil
	})}
	updates := 0
	err := downloadWithProgress(context.Background(), "https://example.invalid/source.pbf", path, func(int64, int64) { updates++ })
	if err == nil || updates != 1 {
		t.Fatalf("rename failure err=%v, updates=%d", err, updates)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("destination changed: %v, %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary source left behind: %v, %v", entries, err)
	}
}

func TestDownloadWithProgressKeepsNewFilePermissions(t *testing.T) {
	dir := t.TempDir()
	control, err := os.Create(filepath.Join(dir, "control"))
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	want, err := control.Stat()
	if err != nil {
		t.Fatal(err)
	}
	originalClient := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = originalClient })
	http.DefaultClient = &http.Client{Transport: sourceRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 10, Body: io.NopCloser(strings.NewReader("downloaded"))}, nil
	})}
	path := filepath.Join(dir, "source.pbf")
	if err := downloadWithProgress(context.Background(), "https://example.invalid/source.pbf", path, func(int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode().Perm() != want.Mode().Perm() {
		t.Fatalf("new source permissions=%v, want normal file permissions %v", got.Mode().Perm(), want.Mode().Perm())
	}
}
