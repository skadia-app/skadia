//go:build !unix

package offlinemap

// fsyncDir does nothing where directories cannot be synced on their own;
// the file system records renames and removals itself there.
func fsyncDir(string) error { return nil }
