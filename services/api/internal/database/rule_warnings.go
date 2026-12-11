package database

import "slices"

// Rule warning codes (automation_rules.last_warning_code). A rule has one
// warning slot; the codes an action sets form its family.
const (
	// RuleWarningGearReferenceInvalid: a set_gear action skipped its gear.
	RuleWarningGearReferenceInvalid = "gear_reference_invalid"
	// RuleWarningTaskNotFound: the run_task schedule is gone or not the
	// rule owner's.
	RuleWarningTaskNotFound = "task_not_found"
	// RuleWarningTaskDisabled: the run_task schedule is switched off.
	RuleWarningTaskDisabled = "task_disabled"
	// RuleWarningTaskNotStartable: the run_task schedule cannot be started
	// by a rule (kind, retired, task not offered or switched off).
	RuleWarningTaskNotStartable = "task_not_startable"
)

// Warning families: the codes one action owns. An action replaces and
// clears only warnings of its own family.
var (
	GearRuleWarnings    = []string{RuleWarningGearReferenceInvalid}
	RunTaskRuleWarnings = []string{RuleWarningTaskNotFound, RuleWarningTaskDisabled, RuleWarningTaskNotStartable}
)

// ruleWarningFamily returns the family of code; a code of no known family
// is a family of its own.
func ruleWarningFamily(code string) []string {
	for _, family := range [][]string{GearRuleWarnings, RunTaskRuleWarnings} {
		if slices.Contains(family, code) {
			return family
		}
	}
	return []string{code}
}
