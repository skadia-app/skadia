//go:build !linux

package offlinemap

// renameNoReplace moves src to dst and fails with an error matching
// fs.ErrExist when dst exists. Without an atomic rename that refuses to
// replace, it links and removes (linkNoReplace).
func renameNoReplace(src, dst string) error { return linkNoReplace(src, dst) }
