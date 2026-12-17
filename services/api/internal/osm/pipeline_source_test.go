package osm

import (
	"context"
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
