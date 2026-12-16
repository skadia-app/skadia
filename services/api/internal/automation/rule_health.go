package automation

import (
	"context"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const ruleWarningGearReferenceInvalid = database.RuleWarningGearReferenceInvalid

type ruleStats struct {
	matched, applied int
	checked          map[string]bool
	warning, message string
}

// Each family contributes either its first error or a clear. Later successes
// cannot mask an earlier failure in the same activity or bulk run.
func (s *ruleStats) observe(family []string, code, message string) {
	if s.checked == nil {
		s.checked = make(map[string]bool)
	}
	for _, c := range family {
		s.checked[c] = true
	}
	if code != "" && (s.warning == "" || warningPriority(code) < warningPriority(s.warning)) {
		s.warning, s.message = code, message
	}
}

func warningPriority(code string) int {
	switch {
	case code == "invalid_reference":
		return 0
	case strings.HasPrefix(code, "webhook_"):
		return 1
	case strings.HasPrefix(code, "task_"), strings.HasPrefix(code, "run_task_"):
		return 2
	default:
		return 3
	}
}

func (s *ruleStats) publish(ctx context.Context, db *database.DB, rule model.AutomationRule, userID string, evaluated bool) error {
	if !evaluated && s.checked == nil && s.applied == 0 {
		return nil
	}
	m := database.RuleMetrics{Applied: s.applied, WarningCode: s.warning, WarningMessage: s.message}
	if evaluated {
		m.Matched = &s.matched
	}
	for code := range s.checked {
		m.Clear = append(m.Clear, code)
	}
	return db.PublishRuleMetrics(ctx, rule.ID, userID, rule.Version, m)
}
