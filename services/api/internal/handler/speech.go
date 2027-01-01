package handler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// States of dictation besides those of the model (ml.SpeechState).
const (
	speechOff         = "off"         // switched off by the admin
	speechUnavailable = "unavailable" // no service, or one that is older than dictation
)

// speechStatus is what every user may know about dictation.
type speechStatus struct {
	State   string `json:"state"` // off, unavailable, missing, loading, ready or failed
	Present int64  `json:"present"`
	Size    int64  `json:"size"`
}

// speechAdminStatus is what the choice of the model shows.
type speechAdminStatus struct {
	speechStatus
	Model     string           `json:"model"`
	Reason    string           `json:"reason,omitempty"`
	Installed map[string]int64 `json:"installed"`
}

// speechModel returns the model of the installation. Without one, state says
// why there is no dictation.
func (h *Handler) speechModel() (model, state string) {
	return h.providedSpeechModel(h.Settings.Get(settings.SpeechModelKey).Value)
}

// providedSpeechModel is speechModel for a value of the setting.
func (h *Handler) providedSpeechModel(model string) (_, state string) {
	if h.Config == nil || h.Config.MLServiceURL == "" || h.coreProfile() {
		return "", speechUnavailable
	}
	switch model {
	case "", settings.SpeechModelOff:
		return "", speechOff
	}
	return model, ""
}

func newSpeechStatus(model string, state ml.SpeechState, err error) speechStatus {
	switch {
	case model == "":
		return speechStatus{State: speechOff}
	case err != nil:
		return speechStatus{State: speechUnavailable}
	}
	return speechStatus{State: state.State, Present: state.Present, Size: state.Size}
}

// GetSpeech tells whether dictation can be used. It never starts a download.
//
// GET /api/v1/speech
func (h *Handler) GetSpeech(w http.ResponseWriter, r *http.Request) {
	h.writeSpeechStatus(w, r, h.ML.SpeechState)
}

// PrepareSpeech lets the ML service download the model of the installation if
// it is missing.
//
// POST /api/v1/speech/prepare
func (h *Handler) PrepareSpeech(w http.ResponseWriter, r *http.Request) {
	ask := h.ML.ProvideSpeechModel
	if h.DB != nil {
		// Another server may have stored a new choice. With the previous one,
		// this request would end the download of the new model.
		if err := h.Settings.Reload(r.Context()); err != nil {
			slog.Warn("speech model not requested, the settings cannot be read", "error", err)
			ask = h.ML.SpeechState
		}
	}
	h.writeSpeechStatus(w, r, ask)
}

func (h *Handler) writeSpeechStatus(w http.ResponseWriter, r *http.Request, ask func(context.Context, string) (ml.SpeechState, error)) {
	model, off := h.speechModel()
	if model == "" {
		httputil.WriteJSONNoCache(w, http.StatusOK, speechStatus{State: off})
		return
	}
	state, err := ask(r.Context(), model)
	httputil.WriteJSONNoCache(w, http.StatusOK, newSpeechStatus(model, state, err))
}

// GetAdminSpeech returns the chosen model, its state and the models on disk.
//
// GET /api/v1/admin/speech
func (h *Handler) GetAdminSpeech(w http.ResponseWriter, r *http.Request) {
	status := speechAdminStatus{
		State:     speechUnavailable,
		Model:     h.Settings.Get(settings.SpeechModelKey).Value,
		Installed: map[string]int64{},
	}
	if model, off := h.speechModel(); off != speechUnavailable {
		// Without a model the service still names the files on disk.
		state, err := h.ML.SpeechState(r.Context(), model)
		status.speechStatus = newSpeechStatus(model, state, err)
		status.Reason = state.Reason
		if state.Installed != nil {
			status.Installed = state.Installed
		}
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, status)
}

// applySpeechModel passes a stored choice on: the ML service downloads the
// model or stops a download. If it cannot be reached, a model shows as missing
// until PrepareSpeech requests it.
func (h *Handler) applySpeechModel(ctx context.Context, choice string) {
	model, off := h.providedSpeechModel(choice)
	if off == speechUnavailable {
		return
	}
	if _, err := h.ML.ProvideSpeechModel(context.WithoutCancel(ctx), model); err != nil {
		slog.Warn("the ML service did not take over the speech model", "error", err)
	}
}

// RecognizeSpeech turns a part of a recording into text. The body is 16 kHz
// mono PCM with 16 bits; without one the model only gets ready. Neither the
// audio nor the text is stored or logged.
//
// POST /api/v1/speech/recognize?language=de&final=0
func (h *Handler) RecognizeSpeech(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	language, final := query.Get("language"), query.Get("final")
	if (language != "" && !slices.Contains(ml.SpeechLanguages, language)) || (final != "" && final != "0" && final != "1") {
		writeSpeechProblem(w, r, http.StatusBadRequest, "invalid", "unknown language or value of final")
		return
	}
	model, off := h.speechModel()
	if model == "" {
		status := http.StatusConflict
		if off == speechUnavailable {
			status = http.StatusServiceUnavailable
		}
		writeSpeechProblem(w, r, status, off, "dictation is not available")
		return
	}
	pcm, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ml.SpeechMaxBytes))
	if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
		writeSpeechProblem(w, r, http.StatusRequestEntityTooLarge, "too_large", "at most 40 s of audio per request")
		return
	}
	if err != nil || len(pcm)%2 != 0 {
		writeSpeechProblem(w, r, http.StatusBadRequest, "invalid", "the audio is incomplete")
		return
	}
	text, err := h.ML.RecognizeSpeech(r.Context(), model, language, final == "1", pcm)
	if r.Context().Err() != nil {
		return // Nobody reads the answer.
	}
	if err != nil {
		h.writeSpeechError(w, r, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, text)
}

func (h *Handler) writeSpeechError(w http.ResponseWriter, r *http.Request, err error) {
	code := ml.SpeechFailed
	errors.As(err, &code)
	status, detail := http.StatusServiceUnavailable, "the speech model does not answer"
	switch code {
	case ml.SpeechBusy: // no failure, and the browser tries again
		const status = http.StatusTooManyRequests
		httputil.WriteProblemRetryAfter(w, status, http.StatusText(status), "another recording is being recognized", "speech_busy", r.URL.Path, 2*time.Second)
		return
	case ml.SpeechLoading:
		writeSpeechProblem(w, r, http.StatusConflict, string(code), "the speech model is not there yet")
		return
	case ml.SpeechTooSlow:
		status, detail = http.StatusGatewayTimeout, "the recognition took too long"
	}
	slog.Warn("speech recognition gave no text", "error", err)
	writeSpeechProblem(w, r, status, string(code), detail)
}

func writeSpeechProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	httputil.WriteProblem(w, status, http.StatusText(status), detail, "speech_"+code, r.URL.Path)
}
