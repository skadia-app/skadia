package database

import (
	"strconv"
	"strings"
)

// sqlColumnNames returns the names of a comma-separated column list. The list
// holds plain names only, without expressions or comments.
func sqlColumnNames(list string) []string {
	return strings.Fields(strings.ReplaceAll(list, ",", " "))
}

// sqlParameters lists count query parameters, starting with $first.
func sqlParameters(first, count int) string {
	params := make([]string, count)
	for i := range params {
		params[i] = "$" + strconv.Itoa(first+i)
	}
	return strings.Join(params, ", ")
}
