package osm

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

var testHeaderTS = time.Date(2026, 11, 30, 21, 14, 2, 0, time.UTC)

// headerBlock encodes a HeaderBlock with replication fields.
func headerBlock(url string, seq int64, ts time.Time) []byte {
	var b []byte
	b = protowire.AppendTag(b, 4, protowire.BytesType)
	b = protowire.AppendString(b, "OsmSchema-V0.6")
	b = protowire.AppendTag(b, 16, protowire.BytesType)
	b = protowire.AppendString(b, "test-writer")
	b = protowire.AppendTag(b, 32, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(ts.Unix()))
	b = protowire.AppendTag(b, 33, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(seq))
	b = protowire.AppendTag(b, 34, protowire.BytesType)
	b = protowire.AppendString(b, url)
	return b
}

// pbfFile wraps a blob into a file: length, BlobHeader, Blob, plus some
// trailing bytes standing for data blocks.
func pbfFile(blobType string, blob []byte) []byte {
	var bh []byte
	bh = protowire.AppendTag(bh, 1, protowire.BytesType)
	bh = protowire.AppendString(bh, blobType)
	bh = protowire.AppendTag(bh, 3, protowire.VarintType)
	bh = protowire.AppendVarint(bh, uint64(len(blob)))
	out := binary.BigEndian.AppendUint32(nil, uint32(len(bh)))
	out = append(out, bh...)
	out = append(out, blob...)
	return append(out, bytes.Repeat([]byte{0xAB}, 4096)...)
}

func rawBlob(payload []byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	return protowire.AppendBytes(b, payload)
}

func zlibBlob(payload []byte) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(payload)
	_ = w.Close()
	var b []byte
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(len(payload)))
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	return protowire.AppendBytes(b, z.Bytes())
}

// lz4Literal encodes payload as one literal-only LZ4 block.
func lz4Literal(payload []byte) []byte {
	n := len(payload)
	var out []byte
	if n < 15 {
		out = append(out, byte(n<<4))
	} else {
		out = append(out, 0xF0)
		rest := n - 15
		for rest >= 255 {
			out = append(out, 255)
			rest -= 255
		}
		out = append(out, byte(rest))
	}
	return append(out, payload...)
}

func lz4Blob(payload []byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(len(payload)))
	b = protowire.AppendTag(b, 6, protowire.BytesType)
	return protowire.AppendBytes(b, lz4Literal(payload))
}

func testPBF() []byte {
	return pbfFile("OSMHeader", zlibBlob(headerBlock("https://download.example/area-updates", 4321, testHeaderTS)))
}

func TestReadPBFHeaderCompressions(t *testing.T) {
	hb := headerBlock("https://download.example/area-updates", 4321, testHeaderTS)
	for name, blob := range map[string][]byte{
		"raw":  rawBlob(hb),
		"zlib": zlibBlob(hb),
		"lz4":  lz4Blob(hb),
	} {
		t.Run(name, func(t *testing.T) {
			h, err := readPBFHeader(bytes.NewReader(pbfFile("OSMHeader", blob)))
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if h.ReplicationURL != "https://download.example/area-updates" || h.Sequence != 4321 || !h.Timestamp.Equal(testHeaderTS) {
				t.Fatalf("header = %+v", h)
			}
		})
	}
}

func TestReadPBFHeaderWithoutReplication(t *testing.T) {
	var hb []byte
	hb = protowire.AppendTag(hb, 4, protowire.BytesType)
	hb = protowire.AppendString(hb, "OsmSchema-V0.6")
	h, err := readPBFHeader(bytes.NewReader(pbfFile("OSMHeader", rawBlob(hb))))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if h != (PBFHeader{}) {
		t.Fatalf("header = %+v, want empty", h)
	}
}

func TestReadPBFHeaderRejects(t *testing.T) {
	var zstd []byte
	zstd = protowire.AppendTag(zstd, 7, protowire.BytesType)
	zstd = protowire.AppendBytes(zstd, []byte{1, 2, 3})
	cases := map[string]struct {
		data []byte
		want error
	}{
		"html page":     {[]byte("<!DOCTYPE html><html>not found</html>"), ErrNotPBF},
		"empty":         {nil, ErrNotPBF},
		"data first":    {pbfFile("OSMData", rawBlob([]byte{})), ErrNotPBF},
		"truncated":     {testPBF()[:20], ErrNotPBF},
		"zstd compress": {pbfFile("OSMHeader", zstd), ErrPBFCompression},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := readPBFHeader(bytes.NewReader(tc.data)); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLZ4DecodeBlockWithMatches(t *testing.T) {
	// "abc" literals, then a match of 9 bytes at offset 3 (overlapping), then
	// an empty final literal run.
	src := []byte{(3 << 4) | (9 - 4), 'a', 'b', 'c', 3, 0, 0x00}
	got, err := lz4DecodeBlock(src, 12)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(got) != "abcabcabcabc" {
		t.Fatalf("got %q", got)
	}
	// Long literal run with length extension.
	long := bytes.Repeat([]byte("x"), 300)
	got, err = lz4DecodeBlock(lz4Literal(long), 300)
	if err != nil || !bytes.Equal(got, long) {
		t.Fatalf("long literals: %v", err)
	}
	if _, err := lz4DecodeBlock([]byte{(3 << 4) | 5, 'a', 'b', 'c', 9, 0}, 12); err == nil {
		t.Fatal("want error for an offset before the start")
	}
	if _, err := lz4DecodeBlock(lz4Literal([]byte("abc")), 4); err == nil {
		t.Fatal("want error for a wrong size")
	}
}

func TestCatalogHosts(t *testing.T) {
	hosts := CatalogHosts()
	if len(hosts) == 0 {
		t.Fatal("no catalogue hosts")
	}
	for _, r := range Regions {
		if !NewDownloadClient().Allowed(r.URL) {
			t.Fatalf("catalogue URL %s not allowed", r.URL)
		}
	}
}

// sourceServer serves body with an ETag and Range support.
func sourceServer(t *testing.T, body []byte, etag string) (*httptest.Server, *httpfetch.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/area-latest.osm.pbf" {
			w.Header().Set("Location", "http://"+r.Host+"/area-261130.osm.pbf")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("ETag", etag)
		http.ServeContent(w, r, "area.osm.pbf", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	return srv, httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
		TLSConfig:    srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
}

func TestDownloadSourceCompletesAndRenames(t *testing.T) {
	body := testPBF()
	srv, client := sourceServer(t, body, `"e1"`)
	path := filepath.Join(t.TempDir(), "area-latest.osm.pbf")

	var stored []string
	res, err := DownloadSource(context.Background(), client, SourceDownload{
		URL:            srv.URL + "/area-latest.osm.pbf",
		Path:           path,
		StoreValidator: func(v string) error { stored = append(stored, v); return nil },
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if res.Size != int64(len(body)) || res.Resumed || res.Header.Sequence != 4321 {
		t.Fatalf("result = %+v", res)
	}
	if len(stored) != 2 || stored[0] != `"e1"` || stored[1] != "" {
		t.Fatalf("validator calls = %q, want [\"e1\" \"\"]", stored)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, body) {
		t.Fatal("file content differs")
	}
	if _, err := os.Stat(PartPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("part left behind: %v", err)
	}
}

func TestDownloadSourceContinuesPart(t *testing.T) {
	body := testPBF()
	srv, client := sourceServer(t, body, `"e1"`)
	path := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	if err := os.WriteFile(PartPath(path), body[:100], 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := DownloadSource(context.Background(), client, SourceDownload{
		URL: srv.URL + "/area-latest.osm.pbf", Path: path, Validator: `"e1"`,
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !res.Resumed || res.Size != int64(len(body)) {
		t.Fatalf("result = %+v", res)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, body) {
		t.Fatal("file content differs")
	}
}

func TestDownloadSourceRejectsNonPBF(t *testing.T) {
	srv, client := sourceServer(t, []byte("<!DOCTYPE html><p>maintenance</p>"), `"e1"`)
	path := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	var stored []string
	_, err := DownloadSource(context.Background(), client, SourceDownload{
		URL: srv.URL + "/area-latest.osm.pbf", Path: path,
		StoreValidator: func(v string) error { stored = append(stored, v); return nil },
	})
	if !errors.Is(err, ErrNotPBF) {
		t.Fatalf("err = %v, want ErrNotPBF", err)
	}
	for _, p := range []string{path, PartPath(path)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after a rejected download", filepath.Base(p))
		}
	}
	if len(stored) == 0 || stored[len(stored)-1] != "" {
		t.Fatalf("validator not cleared: %q", stored)
	}
}

func TestDownloadSourceInterruptedKeepsPart(t *testing.T) {
	body := testPBF()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"e1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body[:500])
	}))
	t.Cleanup(srv.Close)
	client := httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
		TLSConfig:    srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
	path := filepath.Join(t.TempDir(), "area-latest.osm.pbf")
	if _, err := DownloadSource(context.Background(), client, SourceDownload{URL: srv.URL + "/f", Path: path}); err == nil {
		t.Fatal("want error for an interrupted download")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("final file written before the download was complete")
	}
	fi, err := os.Stat(PartPath(path))
	if err != nil || fi.Size() != 500 {
		t.Fatalf("part: %v size %v", err, fi)
	}
}
