package storagecleanup

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"
)

// Failure labels are fixed descriptions suitable for task and audit records.
type Failure string

func (f Failure) Error() string { return string(f) }

const ErrMissingBase = Failure("storage directory missing")

func Reason(err error) string {
	if Denied(err) {
		return "permission denied"
	}
	if errors.Is(err, ErrUnconfirmed) {
		return ErrUnconfirmed.Error()
	}
	if kind, ok := errors.AsType[Failure](err); ok {
		return kind.Error()
	}
	return "file removal failed"
}

// OpenBase opens each directory relative to its verified parent. Never resolve
// a configured symlink, including one above the last path component.
func OpenBase(base string) (*os.Root, error) {
	if base == "" {
		return nil, Failure("empty storage directory")
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(abs, "/"), "/") {
		if part == "" {
			continue
		}
		next, err := openDirectory(root, part)
		root.Close()
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrMissingBase
		}
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

func openDirectory(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, Failure("expected directory")
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, Failure("directory changed")
	}
	return child, nil
}

func RemoveAccount(base, user string) error {
	if !ValidID(user) {
		return Failure("invalid account directory")
	}
	root, err := OpenBase(base)
	if err != nil {
		return err
	}
	defer root.Close()
	return removeChild(root, user)
}

func ValidID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func RemoveJob(base, user, job string) error {
	if !ValidID(user) || !ValidID(job) {
		return Failure("invalid job directory")
	}
	root, err := OpenBase(base)
	if err != nil {
		return err
	}
	defer root.Close()
	account, err := openDirectory(root, user)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer account.Close()
	return removeChild(account, job)
}

func removeChild(parent *os.Root, name string) error {
	// One component only: RemoveAll unlinks a symlink at the target itself.
	if _, err := parent.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := parent.RemoveAll(name); err != nil {
		if errors.Is(err, syscall.EBUSY) && emptyDirectory(parent, name) {
			return nil
		}
		return err
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// An account directory may be a mount point. Only its empty root may remain.
func emptyDirectory(parent *os.Root, name string) bool {
	root, err := openDirectory(parent, name)
	if err != nil {
		return false
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	return errors.Is(err, io.EOF)
}

// SeparateStores checks the namespaces before removing any files. Account
// stores can share a root, but none may live inside an account of another
// store. A library also has named directories with registered owners.
func SeparateStores(library string, bases ...string) bool {
	var roots []string
	for _, base := range bases {
		if base == "" {
			continue
		}
		dir, err := filepath.Abs(base)
		if err != nil || dir == "/" {
			return false
		}
		if library != "" {
			lib, err := filepath.Abs(library)
			if err != nil || strings.HasPrefix(dir+"/", lib+"/") || strings.HasPrefix(lib+"/", dir+"/") {
				return false
			}
		}
		for _, other := range roots {
			if NestedAccount(dir, other) || NestedAccount(other, dir) {
				return false
			}
		}
		roots = append(roots, dir)
	}
	return true
}

func NestedAccount(base, other string) bool {
	if base != "" {
		tail, ok := strings.CutPrefix(other, base+"/")
		if !ok {
			return false
		}
		other = tail
	}
	component, _, _ := strings.Cut(other, "/")
	return ValidID(component)
}
