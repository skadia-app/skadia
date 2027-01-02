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
	// Load returns the whole stock of the day or an error, never a part. It
	// fails when the stock is not the one that answered with the signal.
	Load(ctx context.Context, day time.Time, signal string) (Loaded, error)
}

// Loaded is the stock of a source.
type Loaded struct {
	Entries []Entry
	// Again: something that does not decide about the notices, such as a
	// translation, could not be read. The next run loads again.
	Again bool
}

// Layer is the layer of the map that shows the notices of a source.
type Layer string

const (
	LayerClosures  Layer = "closures"
	LayerAvalanche Layer = "avalanche"
	LayerWeather   Layer = "weather"
)

// Source is a feed and the rules that differ between sources.
type Source struct {
	Terms
	Feed
	// Snapshot replaces Signal and Load for sources with conditional requests.
	Snapshot SnapshotFeed
	Layer    Layer
	// TaskKey is the scheduled task that loads the source.
	TaskKey string
	Every   time.Duration
	// StaleAfter: without a success for that long the notices count as
	// outdated, whatever the schedule of the task is.
	StaleAfter time.Duration
	// Retry repeats a failed load. Meanwhile the schedule rests; admins get a
	// message after the last attempt.
	Retry []time.Duration
	// Issues: the source delivers issues that apply for a short time and
	// follow each other, see mergeIssues.
	Issues bool
	// EmptyIsValid: an empty stock means that nothing applies. Otherwise it
	// is an error while notices are stored.
	EmptyIsValid bool
	// MaxUnreadable is the share of unreadable entries a load survives.
	MaxUnreadable float64
}

// Bounds after decompression: of one answer, and of all answers of a stock
// together, about 15 times of what the largest one has today.
const (
	maxPageBytes  = 32 << 20
	maxStockBytes = 128 << 20
)

// request asks for JSON. It says that it comes from Skadia and nothing about
// the installation. An answer other than 200 is an error.
func request(ctx context.Context, client *httpfetch.Client, method, url string) (*http.Response, error) {
	resp, err := client.Do(ctx, method, url, http.Header{
		"Accept": {"application/json"}, "Accept-Encoding": {"gzip"}, "User-Agent": {"Skadia"},
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &httpfetch.StatusError{StatusCode: resp.StatusCode, URL: url}
	}
	return resp, nil
}

// getJSON reads a compressed JSON answer into v and takes its size from what
// is left for the listing.
func getJSON(ctx context.Context, client *httpfetch.Client, url string, left *int64, v any) error {
	resp, err := request(ctx, client, http.MethodGet, url)
	if err != nil {
		return err
	}
	raw, err := readBody(resp, url, left)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("read %s: %w", url, err)
	}
	return nil
}

// readBody reads and closes the body of an answer and takes its size from
// what is left for the whole stock.
func readBody(resp *http.Response, url string, left *int64) ([]byte, error) {
	defer resp.Body.Close()
	body := io.Reader(resp.Body)
	if resp.Header.Get("Content-Encoding") == "gzip" {
		zipped, err := gzip.NewReader(body)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", url, err)
		}
		defer zipped.Close()
		body = zipped
	}
	limit := min(maxPageBytes, *left)
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", url, err)
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("read %s: %w", url, errTooLarge)
	}
	*left -= int64(len(raw))
	return raw, nil
}

var errTooLarge = errors.New("the answer is too large")
