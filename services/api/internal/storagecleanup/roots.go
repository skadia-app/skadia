package storagecleanup

import (
	"path"
	"slices"
	"strings"
)

// LegacyUserRoots returns the top-level directories used before library
// objects moved to keys starting with the account ID.
func LegacyUserRoots() []string {
	return []string{
		"_cache", "_temp", "activity-photos", "gear", "route-photos", "marker-images", "tag-covers", "edits",
		"gear-component", "import-queue", "media-temp",
	}
}

const markerRoot = ".skadia"

func ReservedLibraryRoot(root string) bool {
	return root == markerRoot || slices.Contains(LegacyUserRoots(), root)
}

// OverlapsLibrary checks a normalized transfer prefix in a library bucket.
// Legacy directories contain account IDs one level below the root. A
// sibling of those IDs can still hold transfers.
func OverlapsLibrary(prefix string) bool {
	root, _, _ := strings.Cut(prefix, "/")
	if root == "" || root == markerRoot || ValidID(root) {
		return true
	}
	return slices.Contains(LegacyUserRoots(), root) && (prefix == root || NestedAccount(root, prefix))
}

// S3Prefix matches the path used for transfer objects. Library reservations
// must use the same first component even for older settings with dot segments.
func S3Prefix(prefix string) string {
	clean := path.Clean(strings.Trim(strings.TrimSpace(prefix), "/"))
	if clean == "." {
		return ""
	}
	return clean
}

// ValidateTransferPrefixes checks two normalized prefixes in the same bucket.
// An account directory of one store must never contain the other store.
func ValidateTransferPrefixes(a, b string) error {
	if a == "" || b == "" || a == b || NestedAccount(a, b) || NestedAccount(b, a) {
		return Failure("S3_EXPORTS_PREFIX and S3_IMPORTS_PREFIX must separate account directories in a shared bucket")
	}
	return nil
}
