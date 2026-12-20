//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd || solaris

package importutil

import (
	"golang.org/x/sys/unix"
	"testing"
)

func TestUploadLockError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err, want error
	}{
		{"claimed", nil, nil},
		{"busy", unix.EWOULDBLOCK, ErrUploadDirBusy},
		{"unavailable", unix.EIO, ErrImportLockUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := uploadLockError(tc.err); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
