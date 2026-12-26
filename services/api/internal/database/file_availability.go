package database

// ClaimedAccountsSQL identifies accounts whose files can disappear during cleanup.
const ClaimedAccountsSQL = `SELECT id FROM users WHERE purge_started_at IS NOT NULL`

// AvailableFileSQL applies to user_files without a table alias.
const AvailableFileSQL = `user_files.status <> 'purging' AND user_files.user_id NOT IN (` + ClaimedAccountsSQL + `)`

// ActiveFileSQL applies to user_files aliased as uf.
const ActiveFileSQL = `uf.status = 'active' AND uf.user_id NOT IN (` + ClaimedAccountsSQL + `)`
