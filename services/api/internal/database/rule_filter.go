package database

import (
	"context"
	"errors"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type ActivityRuleFilter struct {
	From, To     *time.Time
	EndExclusive bool
	SportType    string
}

// ParseActivityRuleFilter expands date-only limits to UTC calendar days.
// An explicit timestamp, including the upper bound, denotes an included instant.
func ParseActivityRuleFilter(from, to, sportType string) (ActivityRuleFilter, error) {
	f := ActivityRuleFilter{SportType: sportType}
	if _, ok := sport.GetSportDef(sportType); sportType != "" && !ok {
		return f, errors.New("invalid sport_type")
	}
	for i, value := range []string{from, to} {
		if value == "" {
			continue
		}
		t, err := time.Parse(time.DateOnly, value)
		if err != nil {
			t, err = time.Parse(time.RFC3339, value)
			if err != nil {
				return f, errors.New("expected a date or RFC3339 timestamp")
			}
		} else if i == 1 {
			t = t.AddDate(0, 0, 1)
			f.EndExclusive = true
		}
		if i == 0 {
			f.From = &t
		} else {
			f.To = &t
		}
	}
	if f.From != nil && f.To != nil && (f.From.After(*f.To) || f.EndExclusive && f.From.Equal(*f.To)) {
		return f, errors.New("from must not be after to")
	}
	return f, nil
}

// ListActivityIDsForUserFiltered uses the same ordering and population for
// capped previews and uncapped execution. A zero limit includes every match.
func ListActivityIDsForUserFiltered(ctx context.Context, q Querier, userID string, f ActivityRuleFilter, limit int) ([]string, int, error) {
	rows, err := q.Query(ctx, `SELECT id::text,count(*) OVER()
 FROM activities WHERE user_id=$1
 AND ($2::timestamptz IS NULL OR started_at >= $2)
 AND ($3::timestamptz IS NULL OR started_at < $3 OR (NOT $4::bool AND started_at = $3))
 AND ($5::text='' OR sport_type=$5)
 ORDER BY started_at DESC NULLS LAST,id DESC LIMIT NULLIF($6::int,0)`, userID, f.From, f.To, f.EndExclusive, f.SportType, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var ids []string
	var total int
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &total); err != nil {
			return nil, 0, err
		}
		ids = append(ids, id)
	}
	return ids, total, rows.Err()
}
