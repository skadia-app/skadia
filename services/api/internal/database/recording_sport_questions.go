package database

import (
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

func (page *FusionCasePage) countSportQuestions(rows pgx.Rows) error {
	groups, err := scanRecordingSports(rows)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if len(group.compare().Choices) > 0 {
			page.SportQuestionCount++
		}
	}
	return nil
}
