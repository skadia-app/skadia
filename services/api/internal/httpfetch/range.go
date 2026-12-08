package httpfetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// RangeResult describes the state of a part file after GetRange.
type RangeResult struct {
	// Size is the length of the part file.
	Size int64
	// Total is the length the server announced for the whole file, -1 when
	// unknown.
	Total int64
	// Resumed is true when the server continued the part (206).
	Resumed bool
	// Validator is the validator of the file now in the part ("" when the
	// server sent none).
	Validator string
	// Complete is true when the part holds the whole file: its length is the
	// announced one, or the server announced none and the body ended.
	Complete bool
}

// GetRange downloads rawURL into partPath and continues an existing part.
//
// validator is the validator stored when the part was started ("" = none). An
// existing part is continued only with a validator: the request carries
// "Range: bytes=<len>-" and "If-Range: <validator>". The server answers
//   - 206: the rest is appended;
//   - 200: the file changed (or the server ignores ranges): the part is
//     truncated and the whole file written;
//   - 416 with the part's length as total: the part is already complete;
//     any other 416 to a range request starts over without a range, a 416
//     to a request without a range is a *StatusError.
//
// A part without validator is started over. onValidator (may be nil) is called
// before any byte is written to a truncated part, with the validator of the new
// download (strong ETag, else Last-Modified, else ""), so the caller stores it
// before the part grows. An error from onValidator aborts the download.
//
// On an error the part keeps every byte written so far; a later call
// continues it.
func (c *Client) GetRange(ctx context.Context, rawURL, partPath, validator string,
	onValidator func(string) error, progress func(done, total int64)) (RangeResult, error) {
	var offset int64
	if fi, err := os.Stat(partPath); err == nil && validator != "" {
		offset = fi.Size()
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return RangeResult{}, fmt.Errorf("httpfetch: stat part: %w", err)
	}

	header := http.Header{}
	if offset > 0 {
		header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
		header.Set("If-Range", validator)
	}
	resp, err := c.Do(ctx, http.MethodGet, rawURL, header)
	if err != nil {
		return RangeResult{}, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		if offset == 0 {
			return RangeResult{}, fmt.Errorf("httpfetch: unexpected 206 without range from %s", rawURL)
		}
		start, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			// The server sent another range than asked for; the bytes cannot
			// be appended. Leave the part untouched and report it.
			return RangeResult{}, fmt.Errorf("httpfetch: bad Content-Range %q for offset %d from %s",
				resp.Header.Get("Content-Range"), offset, rawURL)
		}
		f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return RangeResult{}, fmt.Errorf("httpfetch: open part: %w", err)
		}
		n, cerr := copyWithProgress(f, resp.Body, offset, total, progress)
		res := RangeResult{Size: offset + n, Total: total, Resumed: true, Validator: validator}
		return finishPart(f, res, cerr, rawURL)

	case http.StatusOK:
		v := responseValidator(resp.Header)
		if onValidator != nil {
			if err := onValidator(v); err != nil {
				return RangeResult{}, fmt.Errorf("httpfetch: store validator: %w", err)
			}
		}
		f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return RangeResult{}, fmt.Errorf("httpfetch: create part: %w", err)
		}
		total := resp.ContentLength
		n, cerr := copyWithProgress(f, resp.Body, 0, total, progress)
		res := RangeResult{Size: n, Total: total, Validator: v}
		return finishPart(f, res, cerr, rawURL)

	case http.StatusRequestedRangeNotSatisfiable:
		if offset > 0 {
			if _, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok && total == offset {
				return RangeResult{Size: offset, Total: total, Resumed: true, Validator: validator, Complete: true}, nil
			}
		}
		if offset == 0 {
			// A request without a range cannot be unsatisfiable; starting
			// over would send the same request again.
			return RangeResult{}, &StatusError{StatusCode: resp.StatusCode, URL: rawURL}
		}
		// The part is longer than the file or the answer is unusable: start
		// over without a range.
		resp.Body.Close()
		if err := os.Truncate(partPath, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			return RangeResult{}, fmt.Errorf("httpfetch: truncate part: %w", err)
		}
		return c.GetRange(ctx, rawURL, partPath, "", onValidator, progress)

	default:
		return RangeResult{}, &StatusError{StatusCode: resp.StatusCode, URL: rawURL}
	}
}

func finishPart(f *os.File, res RangeResult, copyErr error, rawURL string) (RangeResult, error) {
	syncErr := f.Sync()
	closeErr := f.Close()
	if copyErr != nil {
		return res, fmt.Errorf("httpfetch: download %s: %w", rawURL, copyErr)
	}
	if syncErr != nil {
		return res, fmt.Errorf("httpfetch: sync part: %w", syncErr)
	}
	if closeErr != nil {
		return res, fmt.Errorf("httpfetch: close part: %w", closeErr)
	}
	switch {
	case res.Total < 0:
		res.Complete = true
		res.Total = res.Size
	case res.Size == res.Total:
		res.Complete = true
	case res.Size > res.Total:
		return res, fmt.Errorf("httpfetch: part of %s longer than announced: %d > %d", rawURL, res.Size, res.Total)
	default:
		return res, fmt.Errorf("httpfetch: body of %s ended early: %d of %d bytes", rawURL, res.Size, res.Total)
	}
	return res, nil
}

// responseValidator returns the validator usable in If-Range: a strong ETag,
// else Last-Modified, else "". A weak ETag cannot be used in If-Range.
func responseValidator(h http.Header) string {
	if et := strings.TrimSpace(h.Get("ETag")); et != "" && !strings.HasPrefix(et, "W/") {
		return et
	}
	return strings.TrimSpace(h.Get("Last-Modified"))
}

// parseContentRange parses "bytes <start>-<end>/<total>" and "bytes */<total>".
// total is -1 for "*".
func parseContentRange(v string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, false
	}
	rng, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	if tot == "*" {
		total = -1
	} else {
		t, err := strconv.ParseInt(tot, 10, 64)
		if err != nil || t < 0 {
			return 0, 0, false
		}
		total = t
	}
	if rng == "*" {
		return 0, total, true
	}
	s, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, false
	}
	st, err := strconv.ParseInt(s, 10, 64)
	if err != nil || st < 0 {
		return 0, 0, false
	}
	return st, total, true
}
