//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !solaris

package importutil

import "os"

const uploadDirectorySupported = false

func uploadIdentity(os.FileInfo, string) string { return "" }
func lockUpload(*os.File) error                 { return ErrImportLockUnavailable }

func removeUploadDirectory(*os.Root, string) error { return ErrImportLockUnavailable }
