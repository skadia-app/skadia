package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestImportDownloadContract(t *testing.T) {
	const payload = "synthetic"
	const limit = int64(len(payload))
	for _, tc := range []struct {
		name     string
		upstream int
		length   int64
		status   int
		reason   string
		unread   bool
	}{
		{"non-success before size check", 404, limit + 1, 502, "network request failed", true},
		{"provider unavailable", 503, -1, 502, "network request failed", true},
		{"rate limit", 429, -1, 502, "rate limited", true},
		{"denied", 403, -1, 502, "permission denied", true},
		{"known oversize", 200, limit + 1, 413, "file too large", true},
		{"chunked oversize", 200, -1, 413, "file too large", false},
		{"incorrect length", 200, 1, 413, "file too large", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(payload + "xx")
			rec := httptest.NewRecorder()
			data, ok := readImportDownload(rec, &http.Response{StatusCode: tc.upstream, ContentLength: tc.length, Body: io.NopCloser(body)}, limit)
			if ok || data != nil || rec.Code != tc.status || rec.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status=%d ok=%v body=%s", rec.Code, ok, rec.Body)
			}
			var problem struct{ Detail string }
			if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Detail != tc.reason || strings.Contains(rec.Body.String(), payload) {
				t.Fatalf("unexpected problem: %s", rec.Body)
			}
			remaining := 1
			if tc.unread {
				remaining = len(payload) + 2
			}
			if body.Len() != remaining {
				t.Fatalf("remaining bytes=%d want %d", body.Len(), remaining)
			}
		})
	}
	for _, length := range []int64{-1, limit} {
		data, ok := readImportDownload(httptest.NewRecorder(), &http.Response{StatusCode: http.StatusOK, ContentLength: length, Body: io.NopCloser(strings.NewReader(payload))}, limit)
		if !ok || string(data) != payload {
			t.Fatalf("unexpected response: %q %v", data, ok)
		}
	}
	rec := httptest.NewRecorder()
	_, ok := readImportDownload(rec, &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, limit)
	if ok || rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "unexpected end of file") {
		t.Fatalf("read failure: %d %s", rec.Code, rec.Body)
	}
}
