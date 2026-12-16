package handler

import (
	"strconv"
	"strings"
)

// parseIfMatchResult is the outcome of parseIfMatchVersion.
type parseIfMatchResult int

const (
	ifMatchAbsent    parseIfMatchResult = iota // header not sent or wildcard — use legacy path
	ifMatchValid                               // header present and parseable — use concurrency check
	ifMatchMalformed                           // header present but unparseable — caller must return 400
)

// parseIfMatchVersion extracts a numeric version from an If-Match header.
//
// Returns:
//   - ifMatchAbsent   (0)  when the header is missing or the wildcard "*".
//     Callers fall back to the legacy unconditional-update path.
//   - ifMatchValid    (n)  when the header carries a single strong ("N") or
//     weak (W/"N") ETag with a positive decimal integer. Callers use n for
//     the optimistic-concurrency check.
//   - ifMatchMalformed (0) when the header is present but does not conform to
//     the above grammar (no quotes, non-numeric payload, multiple tags, …).
//     Callers must reject the request with 400.
//
// OWS (optional whitespace) around the header value is stripped per RFC 7230.
// Multi-tag values (comma-separated) are rejected as malformed because this
// server sets exactly one ETag per resource and cannot meaningfully evaluate
// a tag list.
func parseIfMatchVersion(raw string) (int64, parseIfMatchResult) {
	v := strings.TrimSpace(raw)
	if v == "" || v == "*" {
		// Absent header or wildcard: both treated as "no version constraint".
		// Wildcard maps to legacy rather than unconditional-match-success
		// because a buggy proxy injecting "*" would otherwise silently disable
		// the concurrency guard.
		return 0, ifMatchAbsent
	}

	// Reject multi-tag values (e.g. `"1", "2"`) — we set exactly one ETag.
	if strings.Contains(v, ",") {
		return 0, ifMatchMalformed
	}

	// Accept both strong `"N"` and weak `W/"N"` forms.
	v = strings.TrimPrefix(v, "W/")

	// The value must now be a quoted string.
	if !strings.HasPrefix(v, `"`) || !strings.HasSuffix(v, `"`) || len(v) < 2 {
		return 0, ifMatchMalformed
	}
	inner := v[1 : len(v)-1]
	if inner == "" || strings.Trim(inner, "0123456789") != "" {
		return 0, ifMatchMalformed
	}

	n, err := strconv.ParseInt(inner, 10, 64)
	if err != nil || n <= 0 {
		return 0, ifMatchMalformed
	}
	return n, ifMatchValid
}
