package geonotice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// reading counts the ways this package reads the sources. Raise it when the
// same answer of a source has to be stored differently: the next run then
// loads the whole stock again and writes every notice.
const reading = 1

// MessageLeftOut is the message of a run whose stock lacks entries. Params:
// skipped (unusable entries), unlicensed (entries without a checked
// license), detail (which ones).
const MessageLeftOut = "geo_notices_left_out"

// Run brings the stored notices of a source up to date. Unless full is set
// it only asks for changes first and is done when there are none. On an
// error the stored stock stays as it is.
func (s Source) Run(ctx context.Context, db *pgxpool.Pool, now time.Time, full bool, message func(code string, params map[string]any)) error {
	if s.Snapshot != nil {
		return s.refreshSnapshot(ctx, db, full)
	}
	stored, err := s.begin(ctx, db, full)
	if err != nil {
		return err
	}
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	asked, err := s.Signal(ctx, day)
	if err != nil {
		return err
	}
	signal := signalOf(day, asked)
	left := stored.left
	if signal == stored.signal {
		if err := s.confirm(ctx, db, signal, now); err != nil {
			return err
		}
	} else if left, err = s.renew(ctx, db, stored, day, asked, now); err != nil {
		return err
	}
	if left.skipped > 0 || left.unlicensed > 0 {
		message(MessageLeftOut, map[string]any{"skipped": left.skipped, "unlicensed": left.unlicensed, "detail": left.detail})
		return nil
	}
	if !s.Issues {
		return nil
	}
	gaps, err := s.gaps(ctx, db, now)
	if err != nil {
		return err
	}
	if gaps.regions > 0 || gaps.reports > 0 {
		message(MessageGaps, map[string]any{"regions": gaps.regions, "reports": gaps.reports, "detail": gaps.detail})
	}
	return nil
}

// renew loads the stock of the day and stores it instead of the one before.
func (s Source) renew(ctx context.Context, db *pgxpool.Pool, stored storedState, day time.Time, asked string, now time.Time) (leftOut, error) {
	loaded, err := s.Load(ctx, day, asked)
	if err != nil {
		return leftOut{}, err
	}
	stock, err := s.sort(loaded.Entries, stored.notices)
	if err != nil {
		return leftOut{}, err
	}
	again := loaded.Again
	if s.Issues {
		later, err := stock.mergeIssues(stored.issues, now)
		if err != nil {
			return leftOut{}, err
		}
		again = again || later
	}
	signal := signalOf(day, asked)
	if again {
		signal = "" // of no stock: the next run loads
	}
	if err := s.save(ctx, db, stock, stored.loads, signal, now); err != nil {
		return leftOut{}, err
	}
	return stock.left, nil
}

// signalOf is the signal of the source together with what else decides about
// the stored stock.
func signalOf(day time.Time, source string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d %s %s %s", reading, termsDigest, day.Format(time.DateOnly), source))
	return hex.EncodeToString(sum[:])
}

// leftOut is what a stock lacks.
type leftOut struct {
	skipped, unlicensed int
	detail              string
}

// stock is a sorted load: the entries to store and the identifiers whose
// stored notice stays.
type stock struct {
	store []Entry
	keep  []string
	left  leftOut
	// unconfirmed are the publishers that are missing from the source while
	// their stored issue still applies.
	unconfirmed []string
}

// maxNamedEntries bounds how many unusable entries the detail of a run names.
const maxNamedEntries = 5

// sort decides about every entry of a load. The license comes first: without
// one that was checked nothing of an entry is stored, readable or not.
// Whether the load as a whole is usable is judged by all that was delivered.
func (s Source) sort(entries []Entry, stored int) (stock, error) {
	if len(entries) == 0 && stored > 0 && !s.EmptyIsValid && !s.Issues {
		return stock{}, errors.New("the source sent no notices at all")
	}
	var out stock
	seen := make(map[string]bool, len(entries))
	unreadable := 0
	var skipped []string
	unlicensed := map[string]int{}
	for _, e := range entries {
		if e.ID == "" || seen[e.ID] {
			return stock{}, fmt.Errorf("the source sent the identifier %q twice or not at all", e.ID)
		}
		seen[e.ID] = true
		if e.Problem != "" {
			unreadable++
		}
		switch {
		case !s.allows(e):
			license := cmp.Or(plainText(strings.TrimSpace(e.License.Name+" "+e.License.URI), 200), "-")
			unlicensed[license+" ("+e.Publisher.Name+")"]++
			out.left.unlicensed++
		case e.Lifted:
			skipped = append(skipped, e.ID+": ends before it starts")
		case e.Problem != "":
			skipped = append(skipped, e.ID+": "+plainText(e.Problem, 200))
			out.keep = append(out.keep, e.ID)
		default:
			out.store = append(out.store, e)
			out.keep = append(out.keep, e.ID)
		}
	}
	if float64(unreadable) > s.MaxUnreadable*float64(len(entries)) {
		return stock{}, fmt.Errorf("%d of %d entries are unreadable: %s", unreadable, len(entries), firstOf(skipped))
	}
	out.left.skipped = len(skipped)
	var detail []string
	for _, name := range slices.Sorted(maps.Keys(unlicensed)) {
		detail = append(detail, fmt.Sprintf("%s: %d", name, unlicensed[name]))
	}
	if len(detail) > maxNamedEntries {
		detail = append(detail[:maxNamedEntries], "…")
	}
	if len(skipped) > 0 {
		detail = append(detail, firstOf(skipped))
	}
	out.left.detail = strings.Join(detail, "; ")
	return out, nil
}

func firstOf(names []string) string {
	if len(names) > maxNamedEntries {
		return strings.Join(names[:maxNamedEntries], "; ") + "; …"
	}
	return strings.Join(names, "; ")
}
