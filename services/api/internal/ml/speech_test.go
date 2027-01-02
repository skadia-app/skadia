package ml

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func speechServer(t *testing.T, status int, body string, check func(*http.Request)) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			check(r)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL)
}

func TestRecognizeSpeech(t *testing.T) {
	client := speechServer(t, http.StatusOK, `{"text":"Synthetic words","samples":2,"speech":true,"incomplete":true}`, func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if got := r.Method + " " + r.URL.RequestURI(); got != "POST /speech/recognize?final=1&language=de&model=nano" || string(body) != "abcd" {
			t.Errorf("request %s with %d bytes", got, len(body))
		}
	})
	got, err := client.RecognizeSpeech(t.Context(), "nano", "de", true, []byte("abcd"))
	if err != nil || got != (SpeechText{Text: "Synthetic words", Samples: 2, Speech: true, Incomplete: true}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	client = speechServer(t, http.StatusOK, `{"text":"Synthetic words","samples":2,"speech":true}`, nil)
	if got, err = client.RecognizeSpeech(t.Context(), "nano", "de", true, []byte("ab")); !errors.Is(err, SpeechFailed) || got != (SpeechText{}) {
		t.Errorf("an answer for more audio than sent: %+v, %v", got, err)
	}
}

func TestSpeechErrorsAreCodes(t *testing.T) {
	for _, test := range []struct {
		status int
		body   string
		want   SpeechError
	}{
		{503, `{"error":"busy"}`, SpeechBusy},
		{503, `{"error":"loading"}`, SpeechLoading},
		{503, `{"error":"failed"}`, SpeechFailed},
		{504, `{"error":"too_slow"}`, SpeechTooSlow},
		{400, `{"error":"unknown_model"}`, SpeechUnavailable},
		{404, `{"detail":"Not Found"}`, SpeechUnavailable},
		{400, `{"error":"private words"}`, SpeechFailed},
		{500, `private words`, SpeechFailed},
		{200, `private words`, SpeechFailed},
	} {
		_, err := speechServer(t, test.status, test.body, nil).RecognizeSpeech(t.Context(), "nano", "", false, nil)
		if !errors.Is(err, test.want) || strings.Contains(err.Error(), "private") {
			t.Errorf("%d %s: %v, want %v", test.status, test.body, err, test.want)
		}
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	for name, client := range map[string]*Client{"none": nil, "no address": NewClient(""), "unreachable": NewClient(gone.URL)} {
		if _, err := client.SpeechState(t.Context(), "nano"); !errors.Is(err, SpeechUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
