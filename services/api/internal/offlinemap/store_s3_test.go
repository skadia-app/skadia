package offlinemap

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// fakeS3 is an in-memory S3 client that records every GetObject range.
type fakeS3 struct {
	mu        sync.Mutex
	objects   map[string][]byte
	uploads   map[string]map[int32][]byte
	gets      []string // ranges of GetObject calls
	puts      int
	parts     int
	aborts    int
	failPart  int32 // UploadPart of this part number fails
	pageSize  int
	ignoreRng bool
}

func newFakeS3() *fakeS3 {
	return &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int32][]byte{}, pageSize: 1000}
}

func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets = append(f.gets, aws.ToString(in.Range))
	b, ok := f.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	if in.Range == nil || f.ignoreRng {
		return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(b)), ContentLength: aws.Int64(int64(len(b)))}, nil
	}
	spec := strings.TrimPrefix(aws.ToString(in.Range), "bytes=")
	a, z, _ := strings.Cut(spec, "-")
	start, _ := strconv.ParseInt(a, 10, 64)
	end, _ := strconv.ParseInt(z, 10, 64)
	if end >= int64(len(b)) {
		end = int64(len(b)) - 1
	}
	if start > end {
		return nil, fmt.Errorf("InvalidRange")
	}
	part := b[start : end+1]
	return &s3.GetObjectOutput{
		Body:          io.NopCloser(bytes.NewReader(part)),
		ContentLength: aws.Int64(int64(len(part))),
		ContentRange:  aws.String(fmt.Sprintf("bytes %d-%d/%d", start, end, len(b))),
	}, nil
}

func (f *fakeS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(b)))}, nil
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	if in.ContentLength != nil && *in.ContentLength != int64(len(b)) {
		return nil, fmt.Errorf("content length %d != %d", *in.ContentLength, len(b))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	f.objects[aws.ToString(in.Key)] = b
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, aws.ToString(in.Key))
	return &s3.DeleteObjectOutput{}, nil
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, aws.ToString(in.Prefix)) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	start := 0
	if in.ContinuationToken != nil {
		start, _ = strconv.Atoi(*in.ContinuationToken)
	}
	end := min(start+f.pageSize, len(keys))
	out := &s3.ListObjectsV2Output{IsTruncated: aws.Bool(end < len(keys))}
	if end < len(keys) {
		out.NextContinuationToken = aws.String(strconv.Itoa(end))
	}
	now := time.Now()
	for _, k := range keys[start:end] {
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(k), Size: aws.Int64(int64(len(f.objects[k]))), LastModified: &now})
	}
	return out, nil
}

func (f *fakeS3) CreateMultipartUpload(_ context.Context, in *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := "u-" + aws.ToString(in.Key)
	f.uploads[id] = map[int32][]byte{}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String(id)}, nil
}

func (f *fakeS3) UploadPart(_ context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if aws.ToInt32(in.PartNumber) == f.failPart {
		return nil, errors.New("part failed")
	}
	f.parts++
	f.uploads[aws.ToString(in.UploadId)][aws.ToInt32(in.PartNumber)] = b
	return &s3.UploadPartOutput{ETag: aws.String(fmt.Sprintf("e%d", aws.ToInt32(in.PartNumber)))}, nil
}

func (f *fakeS3) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := f.uploads[aws.ToString(in.UploadId)]
	var b []byte
	for i, p := range in.MultipartUpload.Parts {
		if aws.ToInt32(p.PartNumber) != int32(i+1) || aws.ToString(p.ETag) != fmt.Sprintf("e%d", i+1) {
			return nil, fmt.Errorf("bad part list")
		}
		b = append(b, parts[int32(i+1)]...)
	}
	delete(f.uploads, aws.ToString(in.UploadId))
	f.objects[aws.ToString(in.Key)] = b
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (f *fakeS3) AbortMultipartUpload(_ context.Context, in *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aborts++
	delete(f.uploads, aws.ToString(in.UploadId))
	return &s3.AbortMultipartUploadOutput{}, nil
}

func (f *fakeS3) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.gets)
}

func newFakeS3Store(t *testing.T, f *fakeS3, part int64) *S3Store {
	t.Helper()
	s, err := newS3StoreWithClient(f, S3Config{Bucket: "skadia-offline-map", PartBytes: part})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// One ranged request per tile read; directories are read once and cached;
// the archive opens with a single request.
func TestS3Store_RangedReads(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, 0)
	ctx := context.Background()
	tiles := zoomTiles(9, 6, 33, 22) // 64 tiles
	for id := range tiles {
		tiles[id] = bytes.Repeat(tileBody(id), 200) // keep tile data beyond the first block
	}
	key := "cells/6-33-22/20261207-3.pmtiles"
	f.objects[key] = buildTestArchive(t, tiles, testArchiveOptions{leafSize: 8, compression: pmtiles.Gzip})

	cache := NewArchiveCache(0)
	dirs := NewDirCache(0)
	a, release, err := cache.AcquireKey(ctx, s, key)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if n := f.getCount(); n != 1 {
		t.Fatalf("open used %d requests, want 1", n)
	}
	if f.gets[0] != "bytes=0-16383" {
		t.Fatalf("first range = %q", f.gets[0])
	}
	if _, counted := cache.Stats(); counted < s3HeadBlockBytes {
		t.Fatalf("archive counted with %d bytes, less than its kept first block", counted)
	}
	pass := func() int {
		before := f.getCount()
		for id, want := range tiles {
			got, ok, err := a.Tile(ctx, id, dirs)
			if err != nil || !ok || !bytes.Equal(got, want) {
				t.Fatalf("tile %d: %v %v", id, ok, err)
			}
		}
		return f.getCount() - before
	}
	// The leaves (8 of them) lie in the first block, kept since the open;
	// every tile read past that block is exactly one ranged request.
	outside := 0
	for id := range tiles {
		ref, ok, err := a.Locate(ctx, id, dirs)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if a.Header().TileDataOffset+ref.offset+uint64(ref.length) > s3HeadBlockBytes {
			outside++
		}
	}
	if outside < len(tiles)/2 {
		t.Fatalf("fixture: only %d of %d tiles outside the first block", outside, len(tiles))
	}
	if n := pass(); n != outside {
		t.Fatalf("first pass: %d requests for %d tiles outside the first block", n, outside)
	}
	if n := pass(); n != outside {
		t.Fatalf("second pass: %d requests for %d tiles outside the first block", n, outside)
	}
	for _, r := range f.gets[1:] {
		if !strings.HasPrefix(r, "bytes=") || strings.HasSuffix(r, "-") {
			t.Fatalf("unbounded or missing range %q", r)
		}
	}
}

func TestS3Store_LeafOutsideFirstBlockCached(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, 0)
	ctx := context.Background()
	tiles := zoomTiles(8, 0, 0, 0) // 65536 tiles → leaves well past 16 KiB
	key := "overview/20261207-1.pmtiles"
	f.objects[key] = buildTestArchive(t, tiles, testArchiveOptions{leafSize: 4096, compression: pmtiles.Gzip})
	obj, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	a, err := OpenArchive(ctx, key, obj)
	if err != nil {
		t.Fatal(err)
	}
	dirs := NewDirCache(0)
	id := pmtiles.ZxyToID(8, 200, 100)
	before := f.getCount()
	if _, ok, err := a.Tile(ctx, id, dirs); err != nil || !ok {
		t.Fatal(ok, err)
	}
	first := f.getCount() - before
	before = f.getCount()
	if _, ok, err := a.Tile(ctx, id+1, dirs); err != nil || !ok {
		t.Fatal(ok, err)
	}
	second := f.getCount() - before
	if first > 2 || second != 1 {
		t.Fatalf("requests: first tile %d (leaf + tile), neighbour %d (tile only)", first, second)
	}
}

func TestS3Store_OpenMissingAndSmallObjects(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, 0)
	ctx := context.Background()
	if _, err := s.Open(ctx, "overview/20261207-1.pmtiles"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Open(ctx, "overview/../x"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key: %v", err)
	}
	small := buildTestArchive(t, zoomTiles(1, 0, 0, 0), testArchiveOptions{})
	f.objects["overview/20261207-2.pmtiles"] = small
	obj, err := s.Open(ctx, "overview/20261207-2.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size() != int64(len(small)) {
		t.Fatalf("size = %d, want %d", obj.Size(), len(small))
	}
	// The kept first block is the whole small object; the archive cache
	// counts it.
	if c := obj.(*s3Object).CachedBytes(); c != int64(len(small)) {
		t.Fatalf("cached bytes = %d, want %d", c, len(small))
	}
	a, err := OpenArchive(ctx, "k", obj)
	if err != nil {
		t.Fatal(err)
	}
	before := f.getCount()
	for id := range zoomTiles(1, 0, 0, 0) {
		if _, ok, err := a.Tile(ctx, id, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	if f.getCount() != before {
		t.Fatal("reads inside the first block issued requests")
	}
	b := make([]byte, 10)
	if n, err := obj.ReadAtContext(ctx, b, obj.Size()-4); n != 4 || !errors.Is(err, io.EOF) {
		t.Fatalf("read past end: %d %v", n, err)
	}
}

func TestS3Store_RangeIgnoredByServer(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, 0)
	ctx := context.Background()
	big := bytes.Repeat([]byte("x"), 40000)
	f.objects["overview/20261207-1.pmtiles"] = big
	f.ignoreRng = true
	obj, err := s.Open(ctx, "overview/20261207-1.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size() != 40000 {
		t.Fatalf("size = %d", obj.Size())
	}
	if _, err := obj.ReadAtContext(ctx, make([]byte, 10), 30000); err == nil {
		t.Fatal("read with an ignored range succeeded")
	}
}

func TestS3Store_PutListDelete(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, s3MinPartBytes)
	ctx := context.Background()
	dir := t.TempDir()
	small := writeScratch(t, dir, "small", []byte("small archive"))
	large := bytes.Repeat([]byte("0123456789abcdef"), (2*s3MinPartBytes+1000)/16)
	largePath := writeScratch(t, dir, "large", large)

	if err := s.Put(ctx, "overview/20261207-1.pmtiles", small); err != nil {
		t.Fatal(err)
	}
	if f.puts != 1 || f.parts != 0 {
		t.Fatalf("small upload: puts %d parts %d", f.puts, f.parts)
	}
	if err := s.Put(ctx, "cells/6-1-2/20261207-2.pmtiles", largePath); err != nil {
		t.Fatal(err)
	}
	if f.parts != 3 {
		t.Fatalf("large upload used %d parts, want 3", f.parts)
	}
	if !bytes.Equal(f.objects["cells/6-1-2/20261207-2.pmtiles"], large) {
		t.Fatal("multipart object differs")
	}
	if err := s.Put(ctx, "overview/20261207-1.pmtiles", largePath); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("overwrite: %v", err)
	}
	if string(f.objects["overview/20261207-1.pmtiles"]) != "small archive" {
		t.Fatal("published object was replaced")
	}

	f.objects["cells/README"] = []byte("x")
	f.objects[s3ProbePrefix+"left"] = []byte("x")
	f.pageSize = 1
	all, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, o := range all {
		keys = append(keys, o.Key)
	}
	if !slices.Equal(keys, []string{"cells/6-1-2/20261207-2.pmtiles", "overview/20261207-1.pmtiles"}) {
		t.Fatalf("list = %v", keys)
	}
	cells, _ := s.List(ctx, "cells/")
	if len(cells) != 1 || cells[0].Size != int64(len(large)) {
		t.Fatalf("list cells/ = %+v", cells)
	}

	if err := s.Delete(ctx, "overview/20261207-1.pmtiles"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "overview/20261207-1.pmtiles"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects["overview/20261207-1.pmtiles"]; ok {
		t.Fatal("not deleted")
	}
}

func TestS3Store_MultipartFailureAborts(t *testing.T) {
	f := newFakeS3()
	f.failPart = 2
	s := newFakeS3Store(t, f, s3MinPartBytes)
	p := writeScratch(t, t.TempDir(), "large", make([]byte, 2*s3MinPartBytes+1))
	if err := s.Put(context.Background(), "overview/20261207-1.pmtiles", p); err == nil {
		t.Fatal("failed part went unnoticed")
	}
	if f.aborts != 1 || len(f.uploads) != 0 {
		t.Fatalf("aborts %d, open uploads %d", f.aborts, len(f.uploads))
	}
	if _, ok := f.objects["overview/20261207-1.pmtiles"]; ok {
		t.Fatal("partial object visible")
	}
}

func TestS3Store_Probe(t *testing.T) {
	f := newFakeS3()
	s := newFakeS3Store(t, f, 0)
	if err := s.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.puts != 1 || len(f.objects) != 0 {
		t.Fatalf("probe: puts %d, objects left %v", f.puts, f.objects)
	}
}

// s3HTTPServer is a minimal S3 endpoint for the real client: GET with a
// range, HEAD, PUT and DELETE on path-style object URLs.
type s3HTTPServer struct {
	mu      sync.Mutex
	objects map[string][]byte
	ranges  []string
}

func (h *s3HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/skadia-offline-map/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.Error(w, "bucket", http.StatusNotFound)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.objects[key]
	notFound := func() {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_ = xml.NewEncoder(w).Encode(struct {
				XMLName xml.Name `xml:"Error"`
				Code    string   `xml:"Code"`
				Message string   `xml:"Message"`
			}{Code: "NoSuchKey", Message: "missing"})
		}
	}
	switch r.Method {
	case http.MethodGet:
		if !ok {
			notFound()
			return
		}
		rng := r.Header.Get("Range")
		h.ranges = append(h.ranges, rng)
		var start, end int64
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		end = min(end, int64(len(b))-1)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(b)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(b[start : end+1])
	case http.MethodHead:
		if !ok {
			notFound()
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
			http.Error(w, "chunked payloads not supported by this fake", http.StatusNotImplemented)
			return
		}
		h.objects[key] = body
		w.Header().Set("ETag", `"x"`)
	case http.MethodDelete:
		delete(h.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method", http.StatusMethodNotAllowed)
	}
}

// The real client against an HTTP fake: ranged reads, Content-Range size,
// NoSuchKey mapping and the publish check.
func TestS3Store_HTTPClient(t *testing.T) {
	h := &s3HTTPServer{objects: map[string][]byte{}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	s, err := NewS3Store(S3Config{Endpoint: srv.URL, AccessKey: "a", SecretKey: "b", ForcePathStyle: true, Bucket: "skadia-offline-map"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key := "cells/6-33-22/20261207-4.pmtiles"
	if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	tiles := zoomTiles(9, 6, 33, 22)
	for id := range tiles {
		tiles[id] = bytes.Repeat(tileBody(id), 300)
	}
	archive := buildTestArchive(t, tiles, testArchiveOptions{compression: pmtiles.Gzip})
	path := filepath.Join(t.TempDir(), "a.tmp")
	if err := os.WriteFile(path, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, key, path); err != nil {
		t.Fatalf("put: %v", err)
	}
	if !bytes.Equal(h.objects[key], archive) {
		t.Fatal("uploaded bytes differ")
	}
	if err := s.Put(ctx, key, path); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second put: %v", err)
	}
	obj, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size() != int64(len(archive)) {
		t.Fatalf("size = %d, want %d", obj.Size(), len(archive))
	}
	a, err := OpenArchive(ctx, key, obj)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.ranges = nil
	h.mu.Unlock()
	for id, want := range tiles {
		got, ok, err := a.Tile(ctx, id, nil)
		if err != nil || !ok || !bytes.Equal(got, want) {
			t.Fatalf("tile %d: %v %v", id, ok, err)
		}
	}
	h.mu.Lock()
	n := len(h.ranges)
	h.mu.Unlock()
	if n > len(tiles) {
		t.Fatalf("%d requests for %d tiles", n, len(tiles))
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}
