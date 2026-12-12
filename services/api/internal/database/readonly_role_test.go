package database

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReadonlyRolePasswordFromDSN(t *testing.T) {
	password, ok, err := ReadonlyRolePasswordFromDSN("postgres://skadia_readonly:secret@postgres:5432/skadia?sslmode=disable")
	if err != nil {
		t.Fatalf("ReadonlyRolePasswordFromDSN: %v", err)
	}
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if password != "secret" {
		t.Fatalf("password = %q, want secret", password)
	}
}

func TestReadonlyRolePasswordFromDSNSkipsNonReadonlyRole(t *testing.T) {
	password, ok, err := ReadonlyRolePasswordFromDSN("postgres://skadia:secret@postgres:5432/skadia?sslmode=disable")
	if err != nil {
		t.Fatalf("ReadonlyRolePasswordFromDSN: %v", err)
	}
	if ok {
		t.Fatalf("ok = true, want false; password=%q", password)
	}
}

func TestReadonlyRolePasswordFromDSNRejectsPlaceholder(t *testing.T) {
	_, ok, err := ReadonlyRolePasswordFromDSN("postgres://skadia_readonly:skadia_readonly_password@postgres:5432/skadia?sslmode=disable")
	if err == nil {
		t.Fatal("err = nil, want placeholder rejection")
	}
	if ok {
		t.Fatal("ok = true, want false")
	}
}

func TestIsReadonlyAuthError(t *testing.T) {
	err := fmt.Errorf("ping readonly database: %w", &pgconn.PgError{Code: "28P01"})
	if !IsReadonlyAuthError(err) {
		t.Fatal("IsReadonlyAuthError = false, want true")
	}
	if IsReadonlyAuthError(fmt.Errorf("ping readonly database: %w", &pgconn.PgError{Code: "3D000"})) {
		t.Fatal("IsReadonlyAuthError = true for non-auth error")
	}
}

func TestRestrictedPasswordsRequireDedicatedCredentials(t *testing.T) {
	t.Setenv("PGPASSWORD", "ambient-test-value")
	if _, ok, err := ReadonlyRolePasswordFromDSN("postgres://skadia_readonly@localhost/example"); err != nil || ok {
		t.Errorf("implicit password accepted or unexpected error: ok=%v err=%v", ok, err)
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, "postgres://owner:owner-test-value@127.0.0.1:1/example")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &DB{Pool: pool}
	const readonly = "postgres://skadia_readonly:owner-test-value@127.0.0.1:1/example"
	const tiles = "postgres://skadia_tiles:owner-test-value@127.0.0.1:1/example"
	_, tileErr := db.EnsureTilesRolePassword(ctx, tiles)
	for name, err := range map[string]error{
		"tile provisioning":     tileErr,
		"readonly provisioning": db.EnsureReadonlyRolePassword(ctx, readonly),
		"readonly login":        db.OpenReadonly(ctx, readonly),
	} {
		if err == nil || !strings.Contains(err.Error(), "owner password") {
			t.Errorf("%s did not reject owner password reuse before connecting", name)
		}
	}
}

func TestRestrictedPasswordsMatchAfterSCRAMPreparation(t *testing.T) {
	ctx := t.Context()
	const owner = "postgres://owner:caf%C3%A9@127.0.0.1:1/example"
	const readonly = "postgres://skadia_readonly:cafe%CC%81@127.0.0.1:1/example"
	const tiles = "postgres://skadia_tiles:cafe%CC%81@127.0.0.1:1/example"
	if !TilesPasswordMatchesOwner(owner, tiles) {
		t.Error("equivalent tile credential accepted")
	}
	pool, err := pgxpool.New(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &DB{Pool: pool}
	_, tileErr := db.EnsureTilesRolePassword(ctx, tiles)
	for _, err := range []error{tileErr, db.EnsureReadonlyRolePassword(ctx, readonly), db.OpenReadonly(ctx, readonly)} {
		if err == nil || !strings.Contains(err.Error(), "owner password") {
			t.Error("expected rejection before connecting")
		}
	}
}
