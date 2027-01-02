package ml

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// SpeechMaxBytes is the most audio of one request: 40 s of 16 kHz mono
	// PCM with 16 bits.
	SpeechMaxBytes = 40 * 16000 * 2

	speechStateTimeout = 5 * time.Second
	// The service itself stops after 100 s, with waiting, the graphics card
	// and the fallback to the CPU. The browser waits longer than this.
	speechRecognizeTimeout = 110 * time.Second
)

// SpeechLanguages are the languages a caller can name.
var SpeechLanguages = []string{"de", "en", "fr", "it", "es"}

// SpeechError is why the service gave no answer, as a fixed code. What was
// said is never part of it.
type SpeechError string

const (
	SpeechBusy    SpeechError = "busy"     // another recording is being recognized
	SpeechLoading SpeechError = "loading"  // the files of the model are not there yet
	SpeechTooSlow SpeechError = "too_slow" // the recognition ran into the time limit
	SpeechFailed  SpeechError = "failed"
	// SpeechUnavailable is a service that cannot be reached, that is older
	// than speech recognition or that does not know the model.
	SpeechUnavailable SpeechError = "unavailable"
)

func (e SpeechError) Error() string { return "speech recognition: " + string(e) }

// SpeechDevice is where a model calculates.
type SpeechDevice struct {
	State  string `json:"state"` // idle, gpu or cpu
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason,omitempty"` // why not on the graphics card
}

// SpeechState is the state of a model in the service.
type SpeechState struct {
	State     string           `json:"state"` // off, missing, loading, ready or failed
	Reason    string           `json:"reason"`
	Present   int64            `json:"present"` // bytes on disk
	Size      int64            `json:"size"`
	RunsOn    *SpeechDevice    `json:"runs_on"`
	Installed map[string]int64 `json:"installed"` // models on disk with their bytes
}

// SpeechText is the recognized part of a recording.
type SpeechText struct {
	Text    string `json:"text"`
	Samples int    `json:"samples"` // audio from the start that is finished
	Speech  bool   `json:"speech"`
	// Incomplete is set when the model stopped early and words are missing.
	Incomplete bool `json:"incomplete"`
}

// SpeechState returns the state of a model. It never starts a download.
func (c *Client) SpeechState(ctx context.Context, model string) (SpeechState, error) {
	return c.speechState(ctx, http.MethodGet, "/speech/state", model)
}

// ProvideSpeechModel lets the service download a model that is missing. An
// empty model stops a running download.
func (c *Client) ProvideSpeechModel(ctx context.Context, model string) (SpeechState, error) {
	return c.speechState(ctx, http.MethodPut, "/speech/model", model)
}

func (c *Client) speechState(ctx context.Context, method, path, model string) (state SpeechState, err error) {
	ctx, cancel := context.WithTimeout(ctx, speechStateTimeout)
	defer cancel()
	err = c.speech(ctx, method, path, url.Values{"model": {model}}, nil, &state)
	return state, err
}

// RecognizeSpeech recognizes the finished part of a recording. Without audio
// it only gets the model ready. An empty language lets the model find out.
func (c *Client) RecognizeSpeech(ctx context.Context, model, language string, final bool, pcm []byte) (text SpeechText, err error) {
	ctx, cancel := context.WithTimeout(ctx, speechRecognizeTimeout)
	defer cancel()
	query := url.Values{"model": {model}, "language": {language}, "final": {"0"}}
	if final {
		query.Set("final", "1")
	}
	if err = c.speech(ctx, http.MethodPost, "/speech/recognize", query, pcm, &text); err != nil {
		return SpeechText{}, err
	}
	if text.Samples < 0 || text.Samples > len(pcm)/2 {
		return SpeechText{}, fmt.Errorf("%w: answer for %d of %d samples", SpeechFailed, text.Samples, len(pcm)/2)
	}
	return text, nil
}

// speech does not log or return the body of an answer: it can contain what
// was said.
func (c *Client) speech(ctx context.Context, method, path string, query url.Values, body []byte, out any) error {
	if c == nil || c.baseURL == "" {
		return SpeechUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path+"?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: build request", SpeechUnavailable)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := c.speechClient.Do(req)
	if err != nil {
		return speechTransportError(ctx, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return speechTransportError(ctx, err)
	}
	if resp.StatusCode == http.StatusOK {
		if json.Unmarshal(data, out) != nil {
			return fmt.Errorf("%w: unreadable answer", SpeechFailed)
		}
		return nil
	}
	var problem struct {
		Error SpeechError `json:"error"`
	}
	_ = json.Unmarshal(data, &problem)
	switch problem.Error {
	case SpeechBusy, SpeechLoading, SpeechTooSlow, SpeechFailed:
		return problem.Error
	case "unknown_model":
		return SpeechUnavailable
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return SpeechUnavailable // a service without speech recognition
	}
	return fmt.Errorf("%w: status %s", SpeechFailed, strconv.Itoa(resp.StatusCode))
}

func speechTransportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return SpeechTooSlow
	}
	return fmt.Errorf("%w: %w", SpeechUnavailable, err)
}
