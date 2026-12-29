package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type SSESink interface {
	Send(event SSEEvent) error
	WriteRaw(frame string) error
	OnChunk(fn func(delta string))
}

type httpSSESink struct {
	mu   sync.Mutex
	w    http.ResponseWriter
	f    http.Flusher
	taps []func(string)
}

func NewHTTPSSESink(w http.ResponseWriter, f http.Flusher) SSESink {
	if f == nil {
		if flusher, ok := w.(http.Flusher); ok {
			f = flusher
		}
	}
	return &httpSSESink{w: w, f: f}
}

func (s *httpSSESink) Send(event SSEEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}

	var taps []func(string)
	s.mu.Lock()
	if err := s.write("data: " + string(payload) + "\n\n"); err != nil {
		s.mu.Unlock()
		return err
	}
	if event.Type == EventChunk && event.Delta != "" && len(s.taps) > 0 {
		taps = append(taps, s.taps...)
	}
	s.mu.Unlock()

	for _, tap := range taps {
		tap(event.Delta)
	}
	return nil
}

func (s *httpSSESink) WriteRaw(frame string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(frame)
}

// Bound both event and heartbeat writes, including the flush. An idle
// stream has no deadline between frames.
func (s *httpSSESink) write(frame string) (err error) {
	ctl := http.NewResponseController(s.w)
	if setErr := ctl.SetWriteDeadline(time.Now().Add(5 * time.Second)); setErr == nil {
		defer func() {
			if clearErr := ctl.SetWriteDeadline(time.Time{}); clearErr != nil {
				err = errors.Join(err, fmt.Errorf("clear stream deadline: %w", clearErr))
			}
		}()
	} else if !errors.Is(setErr, http.ErrNotSupported) {
		return fmt.Errorf("set stream deadline: %w", setErr)
	}
	if _, err := fmt.Fprint(s.w, frame); err != nil {
		return err
	}
	if s.f != nil {
		if err := ctl.Flush(); !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		s.f.Flush()
	}
	return nil
}

func (s *httpSSESink) OnChunk(fn func(delta string)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taps = append(s.taps, fn)
}

// A cancelled confirmation may stop waiting before a blocked write returns.
// The HTTP handler joins these writes before taking its final snapshot.
type confirmationWritesKey struct{}

func TrackConfirmationWrites(ctx context.Context) (context.Context, func()) {
	var writes sync.WaitGroup
	return context.WithValue(ctx, confirmationWritesKey{}, &writes), writes.Wait
}
func WriteConfirmation(ctx context.Context, write func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	run := func() { done <- write() }
	if writes, ok := ctx.Value(confirmationWritesKey{}).(*sync.WaitGroup); ok {
		writes.Go(run)
	} else {
		go run()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
