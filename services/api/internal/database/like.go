package database

import "strings"

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// EscapeLike quotes literal text for a bound LIKE or ILIKE pattern with the
// default backslash escape. Callers add only the wildcards they intend.
func EscapeLike(value string) string {
	return likeEscaper.Replace(value)
}
