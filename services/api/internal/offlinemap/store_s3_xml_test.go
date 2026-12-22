package offlinemap

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Keep the production ListObjectsV2 pagination contract separate from the
// upstream flattened-list regression below: these pages do not interleave lists.
func TestS3Store_XMLListObjectsV2Pagination(t *testing.T) {
	const prefix = "cells/6-33-22/"
	keys := []string{
		prefix + "20261207-1.pmtiles",
		prefix + "20261207-2.pmtiles",
		prefix + "20261207-3.pmtiles",
	}
	var calls atomic.Int32
	client := newS3XMLTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/skadia-test" ||
			q.Get("list-type") != "2" || q.Get("prefix") != prefix || q.Has("delimiter") {
			t.Errorf("unexpected list request: method=%s path=%s query=%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		call := calls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case call == 1 && q.Get("continuation-token") == "":
			_, _ = fmt.Fprintf(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
<Name>skadia-test</Name><Prefix>%s</Prefix><KeyCount>2</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>true</IsTruncated>
<Contents><Key>%s</Key><LastModified>2020-01-02T03:04:05Z</LastModified><Size>11</Size></Contents>
<Contents><Key>%s</Key><LastModified>2020-01-02T03:04:05Z</LastModified><Size>22</Size></Contents>
<NextContinuationToken>page-two</NextContinuationToken></ListBucketResult>`, prefix, keys[0], keys[1])
		case call == 2 && q.Get("continuation-token") == "page-two":
			_, _ = fmt.Fprintf(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
<Name>skadia-test</Name><Prefix>%s</Prefix><KeyCount>1</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>
<Contents><Key>%s</Key><LastModified>2020-01-02T03:04:05Z</LastModified><Size>33</Size></Contents>
</ListBucketResult>`, prefix, keys[2])
		default:
			t.Errorf("unexpected page request %d with token %q", call, q.Get("continuation-token"))
			http.Error(w, "unexpected page", http.StatusBadRequest)
		}
	})
	store, err := newS3StoreWithClient(client, S3Config{Bucket: "skadia-test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := store.List(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	var gotKeys []string
	for i, object := range got {
		gotKeys = append(gotKeys, object.Key)
		if object.Size != int64((i+1)*11) || !object.ModTime.Equal(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)) {
			t.Errorf("object %d metadata = %+v", i, object)
		}
	}
	if !slices.Equal(gotKeys, keys) || calls.Load() != 2 {
		t.Fatalf("keys = %v, requests = %d; want %v in two requests", gotKeys, calls.Load(), keys)
	}
}

// This SDK compatibility test reproduces the documented S3 v1.119.0 decoder
// regression, not a production Skadia ListObjectVersions call. AWS's response
// example places Version, DeleteMarker, Version in that order:
// https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectVersions.html
// The regenerated flattened-list decoder in v1.119.1 retains both versions.
func TestS3SDK_XMLInterleavedObjectVersions(t *testing.T) {
	client := newS3XMLTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/skadia-test" || !r.URL.Query().Has("versions") {
			t.Errorf("unexpected versions request: method=%s path=%s query=%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
<Name>skadia-test</Name><Prefix/><KeyMarker/><VersionIdMarker/><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>
<Version><Key>archive/a.zip</Key><VersionId>version-a</VersionId><IsLatest>true</IsLatest><LastModified>2020-01-02T03:04:05Z</LastModified><ETag>"00000000000000000000000000000001"</ETag><Size>11</Size><StorageClass>STANDARD</StorageClass></Version>
<DeleteMarker><Key>archive/b.zip</Key><VersionId>deleted-b</VersionId><IsLatest>true</IsLatest><LastModified>2020-01-03T03:04:05Z</LastModified></DeleteMarker>
<Version><Key>archive/b.zip</Key><VersionId>version-b</VersionId><IsLatest>false</IsLatest><LastModified>2020-01-02T03:04:05Z</LastModified><ETag>"00000000000000000000000000000002"</ETag><Size>22</Size><StorageClass>STANDARD</StorageClass></Version>
</ListVersionsResult>`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("skadia-test")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Versions) != 2 || len(got.DeleteMarkers) != 1 {
		t.Fatalf("versions = %d, delete markers = %d; want 2 and 1", len(got.Versions), len(got.DeleteMarkers))
	}
	if aws.ToString(got.Versions[0].Key) != "archive/a.zip" ||
		aws.ToString(got.Versions[0].VersionId) != "version-a" ||
		aws.ToInt64(got.Versions[0].Size) != 11 ||
		aws.ToString(got.Versions[1].Key) != "archive/b.zip" ||
		aws.ToString(got.Versions[1].VersionId) != "version-b" ||
		aws.ToInt64(got.Versions[1].Size) != 22 {
		t.Fatalf("versions lost or changed: %+v", got.Versions)
	}
	marker := got.DeleteMarkers[0]
	if aws.ToString(marker.Key) != "archive/b.zip" ||
		aws.ToString(marker.VersionId) != "deleted-b" || !aws.ToBool(marker.IsLatest) {
		t.Fatalf("delete marker lost or changed: %+v", marker)
	}
}

func newS3XMLTestClient(t *testing.T, handler http.HandlerFunc) *s3.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return s3.New(s3.Options{
		BaseEndpoint:     aws.String(server.URL),
		Region:           "us-east-1",
		Credentials:      credentials.NewStaticCredentialsProvider("test-access", "test-secret", ""),
		UsePathStyle:     true,
		HTTPClient:       server.Client(),
		RetryMaxAttempts: 1,
	})
}
