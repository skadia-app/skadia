package geonotice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MessageGaps is the message of a run whose current reports have gaps.
// Params: regions (without an outline), reports (without a readable level),
// detail (which ones).
const MessageGaps = "geo_notices_gaps"

// storedIssue is what is stored of a publisher.
type storedIssue struct {
	until time.Time
	ids   []string
}

func (s Source) storedIssues(ctx context.Context, db *pgxpool.Pool) (map[string]storedIssue, error) {
	rows, err := db.Query(ctx, `
		SELECT publisher_id, max(valid_until), array_agg(external_id)
		FROM geo_notices WHERE source_key = $1 GROUP BY publisher_id`, s.Key)
	if err != nil {
		return nil, err
	}
	issues := map[string]storedIssue{}
	var publisher string
	var i storedIssue
	_, err = pgx.ForEachRow(rows, []any{&publisher, &i.until, &i.ids}, func() error {
		issues[publisher] = storedIssue{i.until, slices.Clone(i.ids)}
		return nil
	})
	return issues, err
}

// mergeIssues decides for each publisher whether the loaded issue replaces
// the stored one:
//
//   - It does as soon as it has begun, except that an issue that is over never
//     replaces a later one.
//   - Otherwise the stored issue stays: when the source has none for the
//     publisher, or one that starts later. again says that there is one.
//   - When the source has none for the publisher although the stored issue
//     still applies, nobody knows whether that is still the current one: the
//     publisher is unconfirmed, and its reports age while others stay fresh.
//   - Nothing at all, or only something that is over, while a stored issue
//     still applies, is an error. So is an issue of which only a part has
//     begun: the rest would appear on the map before its time.
//
// So an issue that is over stays stored until the next one, and the map can
// say that it is over.
func (st *stock) mergeIssues(stored map[string]storedIssue, now time.Time) (again bool, err error) {
	if st.left.unlicensed > 0 {
		return false, nil // nothing of it may stay
	}
	loaded := map[string]issue{}
	complete := map[string]time.Time{} // when all reports have begun
	for _, e := range st.store {
		if e.Notice.From.After(complete[e.Publisher.ID]) {
			complete[e.Publisher.ID] = e.Notice.From
		}
		i, ok := loaded[e.Publisher.ID]
		if !ok || e.Notice.From.Before(i.from) {
			i.from = e.Notice.From
		}
		if e.Notice.Until.After(i.until) {
			i.until = e.Notice.Until
		}
		loaded[e.Publisher.ID] = i
	}
	stays := map[string]bool{}
	for publisher, old := range stored {
		if _, ok := loaded[publisher]; ok {
			continue
		}
		if len(loaded) == 0 && old.until.After(now) {
			return false, errors.New("the source sent nothing while its last issue still applies")
		}
		stays[publisher] = true
		if old.until.After(now) {
			st.unconfirmed = append(st.unconfirmed, publisher)
		}
	}
	for publisher, i := range loaded {
		old, ok := stored[publisher]
		over := !i.until.After(now)
		switch {
		case i.from.After(now):
			stays[publisher], again = true, true
		case complete[publisher].After(now):
			return false, fmt.Errorf("only a part of the reports of %s has begun", publisher)
		case over && old.until.After(now):
			return false, fmt.Errorf("the source sent an issue of %s that ended at %s while a later one still applies", publisher, i.until.Format(time.RFC3339))
		case over && ok && i.until.Before(old.until):
			stays[publisher] = true
		}
	}
	st.store = slices.DeleteFunc(st.store, func(e Entry) bool { return stays[e.Publisher.ID] })
	st.keep = nil
	for _, e := range st.store {
		st.keep = append(st.keep, e.ID)
	}
	for publisher := range stays {
		st.keep = append(st.keep, stored[publisher].ids...)
	}
	return again, nil
}

// gaps is what the reports that apply at the time lack.
type gaps struct {
	regions, reports int
	detail           string
}

func (s Source) gaps(ctx context.Context, db *pgxpool.Pool, now time.Time) (g gaps, err error) {
	var names []string
	if err := db.QueryRow(ctx, `
		SELECT coalesce(sum(jsonb_array_length(coalesce(report->'unknown_regions', '[]'))), 0),
		       count(*) FILTER (WHERE report->>'no_level' = $3),
		       coalesce(array_agg(external_id ORDER BY external_id) FILTER (WHERE report->>'no_level' = $3), '{}')
		       || coalesce((SELECT array_agg(region ORDER BY region) FROM geo_notices u, jsonb_array_elements_text(u.report->'unknown_regions') AS region
		                    WHERE u.source_key = $1 AND u.valid_until > $2), '{}')
		FROM geo_notices WHERE source_key = $1 AND valid_until > $2`, s.Key, now, Unreadable).Scan(&g.regions, &g.reports, &names); err != nil {
		return gaps{}, fmt.Errorf("read the gaps of the reports: %w", err)
	}
	g.detail = firstOf(names)
	return g, nil
}
