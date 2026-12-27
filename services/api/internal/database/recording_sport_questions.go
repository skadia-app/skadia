package database

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// RecordingSportChoice contains only the fields shared by a group. Virtual
// status belongs to an individual track and cannot be selected here.
type RecordingSportChoice struct {
	SportType  string  `json:"sport_type"`
	SubType    *string `json:"sub_type"`
	IsElectric bool    `json:"is_electric"`
	IsIndoor   bool    `json:"is_indoor"`
}

type RecordingSportQuestion struct {
	Choices   []RecordingSportChoice `json:"choices"`
	Suggested RecordingSportChoice   `json:"suggested"`
}

func recordingChoice(s sport.Snapshot) RecordingSportChoice {
	return RecordingSportChoice{SportType: s.Sport, SubType: nullString(s.SubType), IsElectric: s.IsElectric, IsIndoor: s.IsIndoor}
}

func (g *recordingSports) question() *RecordingSportQuestion {
	if g == nil {
		return nil
	}
	result := g.compare()
	if len(result.Choices) == 0 {
		return nil
	}
	q := &RecordingSportQuestion{Suggested: recordingChoice(result.Sport)}
	for _, s := range result.Choices {
		q.Choices = append(q.Choices, recordingChoice(s))
	}
	return q
}

// A retry delay only affects background work. Include the matched members
// of each candidate group because they supply the reference sport.
const pendingRecordingSports = `EXISTS (SELECT FROM recording_group_members pending
	WHERE pending.group_id=g.id AND pending.sport_sync IN ('new','open'))`

// The count and the filtered overview use the same candidates and comparison.
// Membership state alone cannot tell whether a question is still open.
func openRecordingQuestions(rows pgx.Rows) (map[string]*RecordingSportQuestion, error) {
	groups, err := scanRecordingSports(rows)
	if err != nil {
		return nil, err
	}
	return recordingQuestions(groups), nil
}

func recordingQuestions(groups map[string]*recordingSports) map[string]*RecordingSportQuestion {
	questions := make(map[string]*RecordingSportQuestion)
	for id, group := range groups {
		if q := group.question(); q != nil {
			questions[id] = q
		}
	}
	return questions
}

func (page *FusionCasePage) countSportQuestions(rows pgx.Rows) error {
	questions, err := openRecordingQuestions(rows)
	page.SportQuestionCount = len(questions)
	return err
}

// Compare the choices themselves, including the modifiers, independently
// of their order and of which one is currently suggested.
func sameRecordingChoices(current []sport.Snapshot, shown []RecordingSportChoice) bool {
	if len(current) == 0 || len(current) != len(shown) {
		return false
	}
	remaining := make(map[sport.Snapshot]bool, len(current))
	for _, s := range current {
		remaining[s] = true
	}
	for _, c := range shown {
		s := sport.Snapshot{Sport: c.SportType, SubType: derefOr(c.SubType, ""), IsElectric: c.IsElectric, IsIndoor: c.IsIndoor}
		if !remaining[s] {
			return false
		}
		delete(remaining, s)
	}
	return len(remaining) == 0
}

// KeepRecordingSports acknowledges the current conflict without editing
// recordings, their import questions or the origin of their sports.
func (db *DB) KeepRecordingSports(ctx context.Context, userID, groupID string, shown []RecordingSportChoice) error {
	return db.changeGroupSport(ctx, userID, groupID, func(tx pgx.Tx) error {
		groups, err := loadRecordingSports(ctx, tx, userID, []string{groupID})
		if err != nil {
			return err
		}
		group := groups[groupID]
		if group == nil || !sameRecordingChoices(group.compare().Choices, shown) {
			return ErrRecordingGroupsChanged
		}
		if _, err := tx.Exec(ctx, `UPDATE recording_groups SET sport_choice='keep',sport_attempts=0,sport_retry_at=NULL
			WHERE id=$1 AND user_id=$2`, groupID, userID); err != nil {
			return err
		}
		return saveComparisonTx(ctx, tx, userID, groupID, nil, false)
	})
}
