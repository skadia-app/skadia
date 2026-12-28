// Package publicerr formats failures for responses and job records.
package publicerr

import (
	"errors"
	"log/slog"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

const neutral = "internal error"

// Text preserves application errors. Check the whole cause chain before
// formatting, including joined errors and errors wrapped by the driver.
func Text(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if !databaseError(err) && !driverMessage.MatchString(msg) {
		return msg
	}
	if _, historical := err.(stored); !historical {
		slog.Error("database operation failed", "error", err)
	}
	if prefix := retryPrefix.FindString(msg); prefix != "" {
		return prefix + neutral
	}
	return neutral
}

// Some job producers already supply a formatted message.
var driverMessage = regexp.MustCompile(`(?:^|: )(?:receive message failed|write failed): |(?i)SQLSTATE|can't scan into dest|failed to encode args|failed to connect to .*(?:user=|database=)|no rows in result set|(?:ERROR|FATAL|PANIC): .*\(SQL|violates (?:unique|foreign key|check|not-null) constraint|duplicate key value|permission denied for (?:table|view|schema|relation|sequence|function)|row-level security policy`)

func databaseError(err error) bool {
	_, server := errors.AsType[interface {
		error
		SQLState() string
	}](err)
	_, connection := errors.AsType[*pgconn.ConnectError](err)
	_, scan := errors.AsType[pgx.ScanArgError](err)
	_, config := errors.AsType[*pgconn.ParseConfigError](err)
	_, prepare := errors.AsType[*pgconn.PrepareError](err)
	return server || connection || config || prepare || scan ||
		dbaccount.Refused(err) || errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) || errors.Is(err, pgx.ErrTxClosed) || errors.Is(err, pgx.ErrTxCommitRollback)
}

type stored string

func (s stored) Error() string { return string(s) }

// Stored applies the same checks to previously formatted job messages.
// Never rewrite the row or log an older message on each poll.
func Stored(msg *string) *string {
	if msg == nil {
		return nil
	}
	return new(Text(stored(*msg)))
}

var retryPrefix = regexp.MustCompile(`^giving up after [0-9]+ transient failures: `)
