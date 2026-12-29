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
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, Failure("symbolic links are not allowed in the directory path")
	}
	if !before.IsDir() {
		return nil, Failure("expected directory")
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil {
		child.Close()
		return nil, err
	}
	if !os.SameFile(before, after) {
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
	return removeChild(root, user, syncDirectory)
}

func ValidID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func RemoveJob(base, user, job string) error {
	return removeJob(base, user, job, syncDirectory)
}

func removeJob(base, user, job string, syncDir func(*os.Root) error) error {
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
		return syncDir(root)
	}
	if err != nil {
		return err
	}
	defer account.Close()
	return removeChild(account, job, syncDir)
}

func removeChild(parent *os.Root, name string, syncDir func(*os.Root) error) error {
	// RemoveAll also succeeds for an absent entry. A previous attempt may
	// have removed it without making the directory update durable.
	return confirmRemoval(parent, name, parent.RemoveAll(name), syncDir)
}

func confirmRemoval(parent *os.Root, name string, removal error, syncDir func(*os.Root) error) error {
	if removal != nil {
		if !errors.Is(removal, syscall.EBUSY) {
			return removal
		}
		// A separately mounted directory may remain, but the removal of
		// its contents must be durable on that filesystem as well.
		child, err := openDirectory(parent, name)
		if err != nil {
			return err
		}
		defer child.Close()
		dir, err := child.Open(".")
		if err != nil {
			return err
		}
		defer dir.Close()
		if _, err := dir.Readdirnames(1); !errors.Is(err, io.EOF) {
			if err != nil {
				return err
			}
			return removal
		}
		if err := syncDir(child); err != nil {
			return err
		}
	}
	return syncDir(parent)
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return directorySyncResult(dir.Sync())
}

func directorySyncResult(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.ENOSYS):
		return Failure("directory synchronization unsupported")
	default:
		return Failure("directory synchronization failed")
	}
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
