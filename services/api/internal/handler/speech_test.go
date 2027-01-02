package handler

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// speechHandler returns a handler whose ML service gives answer, and the
// requests the service got.
func speechHandler(t *testing.T, model, profile string, status int, answer string) (*Handler, *[]string) {
	t.Helper()
	requests := &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		request := r.Method + " " + r.URL.RequestURI()
		if len(body) > 0 {
			request += " " + strconv.Itoa(len(body))
		}
		*requests = append(*requests, request)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return &Handler{
		ML:       ml.NewClient(server.URL),
		Settings: settings.NewStoreForTest(map[string]string{settings.SpeechModelKey: model}),
		Config:   &HandlerConfig{MLServiceURL: server.URL, DeploymentProfile: profile},
	}, requests
}

func speechRequest(handle http.HandlerFunc, target string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handle(rec, httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body)))
	return rec
}

func TestSpeechStatus(t *testing.T) {
	const loading = `{"state":"loading","reason":"","present":3,"size":9,"installed":{"large":5}}`
	for _, test := range []struct {
		name, model, profile string
		status               int
		answer, want         string
		asked                int
	}{
		{"loading", "nano", "full", 200, loading, `{"state":"loading","present":3,"size":9}`, 1},
		{"reason only for admins", "nano", "full", 200, `{"state":"failed","reason":"space"}`, `{"state":"failed","present":0,"size":0}`, 1},
		{"switched off", "off", "full", 200, loading, `{"state":"off","present":0,"size":0}`, 0},
		{"core profile", "nano", "core", 200, loading, `{"state":"unavailable","present":0,"size":0}`, 0},
		{"older service", "nano", "full", 404, `{"detail":"Not Found"}`, `{"state":"unavailable","present":0,"size":0}`, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, requests := speechHandler(t, test.model, test.profile, test.status, test.answer)
			for path, handle := range map[string]http.HandlerFunc{"GET /speech/state": h.GetSpeech, "PUT /speech/model": h.PrepareSpeech} {
				*requests = nil
				rec := speechRequest(handle, "/", nil)
				if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != test.want {
					t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
				}
				if len(*requests) != test.asked || test.asked == 1 && (*requests)[0] != path+"?model=nano" {
					t.Errorf("requests %v, want %d of %s", *requests, test.asked, path)
				}
			}
		})
	}
}

func TestAdminSpeechNamesModelsOnDiskWhenOff(t *testing.T) {
	h, requests := speechHandler(t, "off", "full", 200, `{"state":"off","installed":{"large":5}}`)
	rec := speechRequest(h.GetAdminSpeech, "/", nil)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"state":"off","present":0,"size":0,"model":"off","installed":{"large":5}}` {
		t.Errorf("answer %s", got)
	}
	if len(*requests) != 1 || (*requests)[0] != "GET /speech/state?model=" {
		t.Errorf("requests %v", *requests)
	}
}

func TestApplySpeechModelStopsDownloadWhenOff(t *testing.T) {
	h, requests := speechHandler(t, "off", "full", 200, `{"state":"off"}`)
	h.applySpeechModel(t.Context(), settings.SpeechModelOff)
	if len(*requests) != 1 || (*requests)[0] != "PUT /speech/model?model=" {
		t.Errorf("requests %v", *requests)
	}
}

func TestRecognizeSpeechHandler(t *testing.T) {
	log := &bytes.Buffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	for _, test := range []struct {
		name, model, query string
		size, status       int
		answer             string
		want               int
		code               string
		asked              int
	}{
		{"text", "large", "?language=fr&final=1", ml.SpeechMaxBytes, 200, `{"text":"private words","samples":640000,"speech":true,"incomplete":true}`, 200, `"incomplete":true`, 1},
		{"automatic language", "large", "", 0, 200, `{"text":"","samples":0,"speech":false}`, 200, `"speech":false`, 1},
		{"too large", "large", "", ml.SpeechMaxBytes + 1, 200, ``, 413, "speech_too_large", 0},
		{"half a sample", "large", "", 3, 200, ``, 400, "speech_invalid", 0},
		{"unknown language", "large", "?language=pt", 2, 200, ``, 400, "speech_invalid", 0},
		{"switched off", "off", "", 2, 200, ``, 409, "speech_off", 0},
		{"busy", "large", "", 2, 503, `{"error":"busy"}`, 429, "speech_busy", 1},
		{"loading", "large", "", 2, 503, `{"error":"loading"}`, 409, "speech_loading", 1},
		{"too slow", "large", "", 2, 504, `{"error":"too_slow"}`, 504, "speech_too_slow", 1},
		{"older service", "large", "", 2, 404, `private words`, 503, "speech_unavailable", 1},
		{"broken answer", "large", "", 2, 200, `private words`, 503, "speech_failed", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, requests := speechHandler(t, test.model, "full", test.status, test.answer)
			rec := speechRequest(h.RecognizeSpeech, "/speech/recognize"+test.query, make([]byte, test.size))
			if rec.Code != test.want || !strings.Contains(rec.Body.String(), test.code) {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			if len(*requests) != test.asked || test.asked == 1 && !strings.Contains((*requests)[0], "model=large") {
				t.Errorf("requests %v", *requests)
			}
			if test.name == "text" && (*requests)[0] != "POST /speech/recognize?final=1&language=fr&model=large 1280000" {
				t.Errorf("request %s", (*requests)[0])
			}
		})
	}
	// A browser that is gone gets nothing, and that is no failure.
	h, _ := speechHandler(t, "large", "full", 200, `{}`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := httptest.NewRecorder()
	logged := log.String()
	h.RecognizeSpeech(rec, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
	if rec.Body.Len() > 0 || log.String() != logged {
		t.Errorf("answer %s, log %s", rec.Body, log)
	}
	if !strings.Contains(logged, "too_slow") || strings.Contains(logged, "private") {
		t.Error("the log lacks the codes or repeats what was said")
	}
}
