package testdb

import (
	"strings"
	"testing"
)

func TestBuildReadonlyDSNRewritesCredentialsAndStripsQueryCreds(t *testing.T) {
	const (
		role     = "skadia_test_ro_aaaaaaaaaaaa"
		password = "testpassword"
	)
	got, err := buildReadonlyDSN(
		"postgres://skadia:dev@localhost:5432/skadia_test_aaaaaaaaaaaa?sslmode=disable&user=old&password=old",
		role,
		password,
	)
	if err != nil {
		t.Fatalf("buildReadonlyDSN: %v", err)
	}
	if !strings.HasPrefix(got, "postgres://"+role+":"+password+"@localhost:5432/skadia_test_aaaaaaaaaaaa?") {
		t.Fatalf("unexpected rewritten DSN: %q", got)
	}
	if strings.Contains(got, "user=") || strings.Contains(got, "password=") {
		t.Fatalf("rewritten DSN retained user/password query params: %q", got)
	}
	if !strings.Contains(got, "sslmode=disable") {
		t.Fatalf("rewritten DSN lost sslmode query param: %q", got)
	}
}

func TestBuildReadonlyDSNRejectsNonURIDSN(t *testing.T) {
	_, err := buildReadonlyDSN(
		"host=localhost port=5432 user=skadia dbname=skadia_test_aaaaaaaaaaaa",
		"skadia_test_ro_aaaaaaaaaaaa",
		"testpassword",
	)
	if err == nil || !strings.Contains(err.Error(), "URI scheme") {
		t.Fatalf("expected URI scheme error for libpq key-value DSN, got %v", err)
	}
}
