package database

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	// issuesCredential finds the statements that issue a session or a key.
	issuesCredential = regexp.MustCompile(`(?i)insert\s+into\s+(public\.)?(refresh_tokens|user_api_keys|auth_codes)\b`)
	// changesAccess finds the statements after which an account signs in again.
	changesAccess = regexp.MustCompile("(?i)update\\s+(public\\.)?users\\s+set\\s[^`\";]*(\\b(password_hash|is_active|is_admin|deleted_at)\\s*=|\\bemail\\s*=\\s*pending_email)")
	// endsSessions finds the statements that belong into EndSessionsTx alone.
	endsSessions = regexp.MustCompile(`(?i)set\s+session_generation\s*=|update\s+(public\.)?refresh_tokens\s+set\s+revoked\s*=\s*true\s+where\s+user_id`)
	declaration  = regexp.MustCompile(`(?m)^(func (\([^)]*\) )?(\w+)|(var|const|type)\b)`)
)

// TestAccountAccessHasOneHome keeps the rules of account_access.go: whoever
// issues a credential asks admitCredentialTx, and whoever changes what an
// account may do ends its sessions with EndSessionsTx.
func TestAccountAccessHasOneHome(t *testing.T) {
	exceptions := map[string]string{
		"claimUserPurge":   "the deletion of the account has ended its sessions",
		"AdminRestoreUser": "the deletion of the account has ended its sessions",
		"CancelDeletion":   "the deletion of the account has ended its sessions",
		"dev_user.go":      "the development user has no sessions",
	}
	used := map[string]string{}
	issuing, changing := 0, 0
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(filepath.ToSlash(path), "/testdb/") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		source := string(raw)
		starts := declaration.FindAllStringSubmatchIndex(source, -1)
		for i, start := range starts {
			end := len(source)
			if i+1 < len(starts) {
				end = starts[i+1][0]
			}
			body, name := source[start[0]:end], ""
			if start[6] >= 0 {
				name = source[start[6]:start[7]]
			}
			if issuesCredential.MatchString(body) {
				if issuing++; !strings.Contains(body, "admitCredentialTx(") {
					t.Errorf("%s: %s issues a credential without admitCredentialTx", path, name)
				}
			}
			if endsSessions.MatchString(body) && name != "EndSessionsTx" {
				t.Errorf("%s: %s ends sessions, which is the task of EndSessionsTx", path, name)
			}
			if !changesAccess.MatchString(body) {
				continue
			}
			changing++
			if strings.Contains(body, "EndSessionsTx(") {
				continue
			}
			known := name
			if exceptions[known] == "" {
				known = filepath.Base(path)
			}
			if exceptions[known] == "" {
				t.Errorf("%s: %s changes what an account may do without EndSessionsTx", path, name)
			}
			used[known] = exceptions[known]
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if issuing != 3 || changing == 0 {
		t.Errorf("found %d places that issue credentials and %d that change accounts; adapt the patterns", issuing, changing)
	}
	if !maps.Equal(used, exceptions) {
		t.Errorf("exceptions in use: %q", slices.Sorted(maps.Keys(used)))
	}
}
