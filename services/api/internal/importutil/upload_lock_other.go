//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !solaris

package importutil

import "os"

func uploadIdentity(os.FileInfo, string) string { return "" }
func lockUpload(*os.File) error                 { return ErrImportLockUnavailable }
