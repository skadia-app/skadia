package database

import (
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

// Sentinel errors returned by DB functions. Callers should use errors.Is
// instead of string-matching on err.Error().
var (
	ErrNotFound              = errors.New("not found")
	ErrActivityNotFound      = errors.New("activity not found")
	ErrGearNotFound          = errors.New("gear not found")
	ErrGearMergeSelf         = errors.New("gear cannot be merged into itself")
	ErrComponentNotFound     = errors.New("component not found")
	ErrChainRotationNotFound = errors.New("chain rotation not found")
	// ErrRotationMetric names a swap interval in a metric rotations do not offer.
	ErrRotationMetric = errors.New("unsupported swap interval metric")
	// ErrRotationName reports a missing or too long name of a rotation.
	ErrRotationName = fmt.Errorf("a rotation name needs 1 to %d characters", MaxRotationName)
	// ErrServiceInterval reports settings of a service interval the caller has to correct.
	ErrServiceInterval        = errors.New("invalid service interval")
	ErrServiceEventNotFound   = errors.New("service event not found")
	ErrBikeSetupNotFound      = errors.New("bike setup not found")
	ErrReadOnly               = errors.New("read-only")
	ErrVirtualHeatmapRequired = errors.New("virtual activities must be excluded from heatmap")
	// ErrNotGroupMember reports that an activity is not a member of the
	// recording group an operation refers to.
	ErrNotGroupMember = errors.New("activity is not a member of the recording group")
	// ErrFusionOperationInProgress reports that another fusion or recording
	// group operation of the same user holds the per-user fusion lock.
	ErrFusionOperationInProgress = errors.New("another fusion operation is in progress for this user")

	// ErrFusionSourceGroupChanged is retryable: a source joined a group before its row was locked.
	ErrFusionSourceGroupChanged = errors.New("a source changed recording group; retry fusion")

	// ErrParentComponentNotFound reports a parent component that does not exist
	// among the components of the gear's owner.
	ErrParentComponentNotFound = errors.New("parent component not found")
)

// isUniqueViolation reports whether err is a Postgres unique-constraint violation (SQLSTATE 23505).
// If constraintName is non-empty, only returns true for that specific constraint.
func isUniqueViolation(err error, constraintName string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23505" {
		return false
	}
	return constraintName == "" || pgErr.ConstraintName == constraintName
}

// isUnreadableValue reports whether Postgres could not read or store a
// submitted value: malformed text, an unreadable or impossible date, a number
// out of range or a character it does not store.
func isUnreadableValue(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && slices.Contains([]string{"22P02", "22007", "22008", "22003", "22021", "22P05"}, pgErr.Code)
}

// isForeignKeyViolation reports whether err violates the named foreign key (SQLSTATE 23503).
func isForeignKeyViolation(err error, constraintName string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23503" && pgErr.ConstraintName == constraintName
}
