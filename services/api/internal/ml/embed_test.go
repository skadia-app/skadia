package ml

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func embedServer(t *testing.T, status int, response any) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != "/embed/text" || req.Text != "trail lake" {
			t.Errorf("unexpected request %s %q (%v)", r.URL.Path, req.Text, err)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL)
}

func TestEmbedText(t *testing.T) {
	vector := make([]float32, PhotoEmbeddingDim)
	vector[0], vector[1] = 0.6, -0.8
	got, err := embedServer(t, http.StatusOK, map[string]any{"embedding": vector, "dim": len(vector)}).EmbedText(t.Context(), "trail lake")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != PhotoEmbeddingDim || got[0] != 0.6 || got[1] != -0.8 {
		t.Fatalf("embedding has %d values, starting with %v", len(got), got[:2])
	}
}

func TestEmbedTextRejectsUnusableAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		status   int
		response any
		want     string
	}{
		"wrong dimension": {http.StatusOK, map[string]any{"embedding": []float32{1, 0}, "dim": 2}, "2 dimensions"},
		"rejected text":   {http.StatusBadRequest, map[string]any{"detail": "text must not be empty"}, "400"},
		"model missing":   {http.StatusServiceUnavailable, map[string]any{"detail": "embedding failed"}, "503"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := embedServer(t, tc.status, tc.response).EmbedText(t.Context(), "trail lake")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// The first request loads the model and can run into the time limit. The next
// one must reach the service again.
func TestEmbedTextRecoversAfterFailedRequests(t *testing.T) {
	ready := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !ready {
			http.Error(w, "loading /models/private-path", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": make([]float32, PhotoEmbeddingDim)})
	}))
	t.Cleanup(server.Close)
	client := NewClient(server.URL)
	for range 5 {
		if _, err := client.EmbedText(t.Context(), "trail lake"); err == nil || strings.Contains(err.Error(), "private-path") {
			t.Fatalf("error = %v, want one without the answer of the service", err)
		}
	}
	ready = true
	if _, err := client.EmbedText(t.Context(), "trail lake"); err != nil {
		t.Fatalf("the client did not recover: %v", err)
	}
}
