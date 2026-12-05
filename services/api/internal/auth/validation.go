package auth

import "regexp"

// usernameRe matches valid usernames: starts with alphanumeric, rest alphanumeric or underscore.
var usernameValidRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_]*$`)

const (
	UsernameMinLen = 3
	UsernameMaxLen = 30

	// PasswordMinLen and PasswordMaxLen mirror the length checks of the
	// registration, admin-create, reset, and change-password handlers.
	PasswordMinLen = 10
	PasswordMaxLen = 1000
)

// ValidatePasswordLength checks the shared password length bounds.
// Returns "password_too_short", "password_too_long", or "".
func ValidatePasswordLength(password string) string {
	if len(password) < PasswordMinLen {
		return "password_too_short"
	}
	if len(password) > PasswordMaxLen {
		return "password_too_long"
	}
	return ""
}

// ValidateUsername checks that a username is 3–30 ASCII alphanumeric/underscore chars,
// starting with an alphanumeric character. Returns an error key or "".
func ValidateUsername(username string) string {
	if len(username) < UsernameMinLen || len(username) > UsernameMaxLen {
		return "username_invalid_length"
	}
	if !usernameValidRe.MatchString(username) {
		return "username_invalid_chars"
	}
	return ""
}
