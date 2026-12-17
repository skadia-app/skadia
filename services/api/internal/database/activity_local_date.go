package database

import "fmt"

// activityLocalDateSQL uses interval offsets because PostgreSQL treats textual
// offsets as POSIX zones, whose sign is the opposite of the stored ISO offsets.
// The fixed-offset branch follows the activity rule range of -14:00 to +14:00.
// alias must be a static SQL alias from the caller, or empty.
func activityLocalDateSQL(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return fmt.Sprintf(`(CASE WHEN %[1]stimezone ~ '^(UTC)?[+-]((0[0-9]|1[0-3]):[0-5][0-9]|14:00)$'
		THEN %[1]sstarted_at AT TIME ZONE (right(%[1]stimezone, 6)::interval)
		ELSE %[1]sstarted_at AT TIME ZONE COALESCE(%[1]stimezone, 'UTC')
	END)::date`, prefix)
}
