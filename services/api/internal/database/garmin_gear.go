package database

// garminTypeSettledSQL is the new garmin_type_settled when the user's change
// of imported gear meets the condition changed: the user's own classification
// is final.
func garminTypeSettledSQL(changed string) string {
	return `garmin_type_settled OR (garmin_gear_id IS NOT NULL AND (` + changed + `))`
}
