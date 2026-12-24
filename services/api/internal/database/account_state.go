package database

// accountNotDeletedSQL holds unless the account is marked as deleted. Its data
// stays until the account is removed for good, so that it can be restored. A
// query that shows it to others uses this condition to leave it out until then.
// userID is a column or parameter that is not null. The deleted accounts are
// read once per query, not per row.
func accountNotDeletedSQL(userID string) string {
	return userID + ` NOT IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)`
}
