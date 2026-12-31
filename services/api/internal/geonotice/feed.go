package geonotice

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// Feed is the adapter of a source. The day is the current one in universal
// time and stays the same for a whole run.
type Feed interface {
	// Signal changes whenever the stock of the day may have changed at the
	// source. It has to be much cheaper than Load.
	Signal(ctx context.Context, day time.Time) (string, error)
	// Load returns the whole stock of the day or an error, never a part.
	Load(ctx context.Context, day time.Time) ([]Entry, error)
}

// Source is a feed and the rules that differ between sources.
type Source struct {
	Terms
	Feed
	// TaskKey is the scheduled task that loads the source.
	TaskKey string
	Every   time.Duration
	// StaleAfter: without a success for that long the notices count as
	// outdated, whatever the schedule of the task is.
	StaleAfter time.Duration
	// EmptyIsValid: an empty stock means that nothing applies. Otherwise it
	// is an error while notices are stored.
	EmptyIsValid bool
	// MaxUnreadable is the share of unreadable entries a load survives.
	MaxUnreadable float64
}

// Bounds after decompression: of one answer, and of all answers of a listing
// together, about 15 times of what the largest one has today.
const (
	maxPageBytes  = 32 << 20
	maxStockBytes = 128 << 20
)

// getJSON reads a compressed JSON answer into v and takes its size from what
// is left for the listing. The request says that it comes from Skadia and
// nothing about the installation.
func getJSON(ctx context.Context, client *httpfetch.Client, url string, left *int64, v any) error {
	resp, err := client.Do(ctx, http.MethodGet, url, http.Header{
		"Accept": {"application/json"}, "Accept-Encoding": {"gzip"}, "User-Agent": {"Skadia"},
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &httpfetch.StatusError{StatusCode: resp.StatusCode, URL: url}
	}
	body := io.Reader(resp.Body)
	if resp.Header.Get("Content-Encoding") == "gzip" {
		zipped, err := gzip.NewReader(body)
		if err != nil {
			return fmt.Errorf("read %s: %w", url, err)
		}
		defer zipped.Close()
		body = zipped
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxPageBytes+1))
	if err != nil {
		return fmt.Errorf("read %s: %w", url, err)
	}
	if *left -= int64(len(raw)); *left < 0 || len(raw) > maxPageBytes {
		return fmt.Errorf("read %s: %w", url, errTooLarge)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("read %s: %w", url, err)
	}
	return nil
}

var errTooLarge = errors.New("the answer is too large")
