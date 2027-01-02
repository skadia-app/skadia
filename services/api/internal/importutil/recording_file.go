package importutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

var (
	// ErrUnreadable means that a file holds no recording that can be read.
	ErrUnreadable = errors.New("the file holds no readable recording")
	// ErrReadingTooLong means that reading a file was given up.
	ErrReadingTooLong = errors.New("reading the file took too long")
	// ErrUnsupportedFormat means that a file is neither FIT nor GPX nor TCX.
	ErrUnsupportedFormat = errors.New("unsupported format")
)

// ParseImport reads the recording in a file of a format that DetectFormat
// names. It returns one activity, or one for each session of a multisport
// recording.
func ParseImport(content []byte, name, format string) ([]*model.ActivityData, error) {
	var data *model.ActivityData
	var err error
	switch format {
	case "fit":
		return fitimport.ParseMultiSessionFIT(content, name)
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(content), name)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(content), name)
	default:
		return nil, ErrUnsupportedFormat
	}
	if err != nil {
		return nil, err
	}
	return []*model.ActivityData{data}, nil
}

// ReadWithin runs parse, which reads one file. It gives up waiting after limit
// with ErrReadingTooLong, but cannot stop the parser. A file without a recording
// and one that breaks the parser give ErrUnreadable.
func ReadWithin(ctx context.Context, limit time.Duration, parse func() ([]*model.ActivityData, error)) ([]*model.ActivityData, error) {
	type parsed struct {
		sessions []*model.ActivityData
		err      error
	}
	done := make(chan parsed, 1)
	dbaccount.Go(ctx, func(context.Context) {
		p := parsed{err: errors.New("the parser broke off")}
		defer func() {
			if broken := recover(); broken != nil {
				slog.Error("import: parser broke off", "error", fmt.Sprintf("%T", broken))
			}
			done <- p
		}()
		p.sessions, p.err = parse()
	})
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case p := <-done:
		if p.err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnreadable, p.err)
		}
		if len(p.sessions) == 0 {
			return nil, ErrUnreadable
		}
		return p.sessions, nil
	case <-timer.C:
		return nil, ErrReadingTooLong
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
