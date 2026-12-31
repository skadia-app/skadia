package database

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestTilesRolePasswordFromDSN(t *testing.T) {
	t.Setenv("PGPASSWORD", "ambient-test-value")
	tests := []struct {
		name     string
		dsn      string
		wantOK   bool
		wantPass string
	}{
		{"tiles role", "postgres://skadia_tiles:tile-secret@postgres:5432/skadia?sslmode=disable", true, "tile-secret"},
		{"scoped role", "postgres://skadia_tiles_skadia:tile-secret@postgres:5432/skadia", true, "tile-secret"},
		{"another database's scoped role", "postgres://skadia_tiles_other:ignored@postgres:5432/skadia", false, ""},
		{"owner role is never touched", "postgres://skadia:owner-secret@postgres:5432/skadia?sslmode=disable", false, ""},
		{"readonly role is never touched", "postgres://skadia_readonly:ro-secret@postgres:5432/skadia?sslmode=disable", false, ""},
		{"no password", "postgres://skadia_tiles@postgres:5432/skadia?sslmode=disable", false, ""},
		{"empty password", "postgres://skadia_tiles:@postgres:5432/skadia?sslmode=disable", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			password, ok, err := TilesRolePasswordFromDSN(tt.dsn)
			if err != nil {
				t.Fatalf("TilesRolePasswordFromDSN: %v", err)
			}
			if ok != tt.wantOK || password != tt.wantPass {
				t.Fatalf("unexpected credential result (applied=%v, want %v)", ok, tt.wantOK)
			}
		})
	}
}

func TestTilesRolePasswordFromDSNRejectsInvalidURL(t *testing.T) {
	_, ok, err := TilesRolePasswordFromDSN("postgres://skadia_tiles:secret@postgres:notaport/skadia")
	if err == nil {
		t.Fatal("err = nil, want parse error")
	}
	if ok {
		t.Fatal("ok = true, want false")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("parse error leaks the password: %v", err)
	}
}

// A connection string for another role must return before the database is
// used, so it can never change that role's password.
func TestEnsureTilesRolePasswordSkipsOtherRoles(t *testing.T) {
	db := &DB{} // no pool: any database access would panic
	applied, err := db.EnsureTilesRolePassword(context.Background(), "postgres://skadia:owner-secret@postgres:5432/skadia?sslmode=disable")
	if err != nil {
		t.Fatalf("EnsureTilesRolePassword: %v", err)
	}
	if applied {
		t.Fatal("applied = true for the owner role, want false")
	}
}

func TestTilesPasswordMatchesOwner(t *testing.T) {
	const owner = "postgres://skadia:shared-secret@postgres:5432/skadia?sslmode=disable"
	tests := []struct {
		name  string
		tiles string
		want  bool
	}{
		{"reused owner password", "postgres://skadia_tiles:shared-secret@postgres:5432/skadia?sslmode=disable", true},
		{"own password", "postgres://skadia_tiles:tiles-secret@postgres:5432/skadia?sslmode=disable", false},
		{"no tiles password", "postgres://skadia_tiles@postgres:5432/skadia?sslmode=disable", false},
		{"unparsable", "postgres://skadia_tiles:shared-secret@postgres:notaport/skadia", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TilesPasswordMatchesOwner(owner, tt.tiles); got != tt.want {
				t.Fatalf("TilesPasswordMatchesOwner = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsConcurrentRoleUpdate(t *testing.T) {
	concurrent := fmt.Errorf("alter role: %w", &pgconn.PgError{Code: "XX000", Message: "tuple concurrently updated"})
	if !isConcurrentRoleUpdate(concurrent) {
		t.Fatal("isConcurrentRoleUpdate = false for a concurrent pg_authid update")
	}
	for _, err := range []error{
		nil,
		errors.New("tuple concurrently updated"),
		&pgconn.PgError{Code: "XX000", Message: "could not open file"},
		&pgconn.PgError{Code: "42501", Message: "permission denied to alter role"},
	} {
		if isConcurrentRoleUpdate(err) {
			t.Fatalf("isConcurrentRoleUpdate(%v) = true, want false", err)
		}
	}
}

var scramVerifierRe = regexp.MustCompile(`^SCRAM-SHA-256\$4096:([A-Za-z0-9+/=]+)\$([A-Za-z0-9+/=]+):([A-Za-z0-9+/=]+)$`)

func TestScramSHA256VerifierFormat(t *testing.T) {
	const password = "synthetic-tiles-password"
	first, err := scramSHA256Verifier(password, scramIterations)
	if err != nil {
		t.Fatalf("scramSHA256Verifier: %v", err)
	}
	second, err := scramSHA256Verifier(password, scramIterations)
	if err != nil {
		t.Fatalf("scramSHA256Verifier: %v", err)
	}
	for _, v := range []string{first, second} {
		m := scramVerifierRe.FindStringSubmatch(v)
		if m == nil {
			t.Fatalf("verifier %q does not have the PostgreSQL SCRAM-SHA-256 format", v)
		}
		if salt, err := base64.StdEncoding.DecodeString(m[1]); err != nil || len(salt) != scramSaltLen {
			t.Fatalf("salt %q: len %d, err %v; want %d bytes", m[1], len(salt), err, scramSaltLen)
		}
		if strings.Contains(v, password) {
			t.Fatal("verifier contains the clear-text password")
		}
	}
	if first == second {
		t.Fatal("two verifiers for the same password share a salt")
	}
}

func TestReplacementVerifier(t *testing.T) {
	const password = "synthetic-tiles-password"
	verifier := func(password string, iterations int) string {
		t.Helper()
		v, err := scramSHA256Verifier(password, iterations)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	own := verifier(password, scramIterations)
	for name, tc := range map[string]struct {
		stored string
		want   int // iterations of the replacement, 0: the stored one stays
	}{
		"same":                      {own, 0},
		"same, more iterations":     {verifier(password, 20000), 0},
		"same, fewer iterations":    {verifier(password, 1000), 0},
		"another":                   {verifier(password+"x", scramIterations), scramIterations},
		"another, more iterations":  {verifier(password+"x", 20000), 20000},
		"another, fewer iterations": {verifier(password+"x", 1000), scramIterations},
		"none":                      {"", scramIterations},
		"md5":                       {"md5" + strings.Repeat("0", 32), scramIterations},
		"no salt":                   {"SCRAM-SHA-256$4096:", scramIterations},
		"bad salt":                  {"SCRAM-SHA-256$4096:%$a:b", scramIterations},
		"cut off":                   {own[:len(own)-4], scramIterations},
	} {
		got, err := replacementVerifier(tc.stored, password)
		iterations, _, _ := scramParameters(got)
		if err != nil || iterations != tc.want || (got == "") != (tc.want == 0) {
			t.Errorf("%s: %d iterations, %v; want %d", name, iterations, err, tc.want)
		}
	}
	if got, err := replacementVerifier(strings.Replace(own, "4096", "1000001", 1), password); err == nil || got != "" {
		t.Error("a verifier with too many iterations was replaced")
	}
}

// TestScramSHA256VerifierRFC7677 checks the derived keys against the
// SCRAM-SHA-256 exchange in RFC 7677 section 3: the server signature and the
// client proof of that exchange must verify with StoredKey and ServerKey.
func TestScramSHA256VerifierRFC7677(t *testing.T) {
	salt, err := base64.StdEncoding.DecodeString("W22ZaJ0SNY7soEsUEjb6gQ==")
	if err != nil {
		t.Fatalf("decode salt: %v", err)
	}
	verifier, err := scramSHA256VerifierWithSalt("pencil", salt, 4096)
	if err != nil {
		t.Fatalf("scramSHA256VerifierWithSalt: %v", err)
	}
	m := scramVerifierRe.FindStringSubmatch(verifier)
	if m == nil {
		t.Fatalf("verifier %q has the wrong format", verifier)
	}
	storedKey, _ := base64.StdEncoding.DecodeString(m[2])
	serverKey, _ := base64.StdEncoding.DecodeString(m[3])

	const authMessage = "n=user,r=rOprNGfwEbeRWgbNEkqO," +
		"r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096," +
		"c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"
	if got := base64.StdEncoding.EncodeToString(hmacSHA256(serverKey, authMessage)); got != "6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=" {
		t.Fatalf("server signature = %s, want the RFC 7677 value", got)
	}
	proof, _ := base64.StdEncoding.DecodeString("dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=")
	clientSignature := hmacSHA256(storedKey, authMessage)
	clientKey := make([]byte, len(proof))
	for i := range proof {
		clientKey[i] = proof[i] ^ clientSignature[i]
	}
	if sum := sha256.Sum256(clientKey); !hmac.Equal(sum[:], storedKey) {
		t.Fatal("RFC 7677 client proof does not verify against StoredKey")
	}
}

// TestSetRolePasswordVerifierLogin stores a verifier for a throwaway role and
// logs in with the clear-text password. It does not touch skadia_tiles: roles
// are shared by every database of the test cluster.
func TestSetRolePasswordVerifierLogin(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	role := "skadia_test_scram_" + hex.EncodeToString(suffix)
	if _, err := pool.Exec(ctx, "CREATE ROLE "+role+" LOGIN"); err != nil {
		t.Fatalf("create role: %v", err)
	}
	database := pgx.Identifier{pool.Config().ConnConfig.Database}.Sanitize()
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "REVOKE CONNECT ON DATABASE "+database+" FROM "+role); err != nil {
			t.Errorf("revoke CONNECT: %v", err)
		}
		if _, err := pool.Exec(context.Background(), "DROP ROLE IF EXISTS "+role); err != nil {
			t.Errorf("drop role %s: %v", role, err)
		}
	})

	if _, err := pool.Exec(ctx, "GRANT CONNECT ON DATABASE "+database+" TO "+role); err != nil {
		t.Fatalf("grant CONNECT: %v", err)
	}
	connect := func(password string) error {
		cfg, err := pgx.ParseConfig(pool.Config().ConnConfig.ConnString())
		if err != nil {
			return err
		}
		cfg.User = role
		cfg.Password = password
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return err
		}
		return conn.Close(ctx)
	}

	for _, password := range []string{"0123456789abcdef0123456789abcdef", "synthetic Pässwörd with 'quotes'"} {
		verifier, err := scramSHA256Verifier(password, scramIterations)
		if err != nil {
			t.Fatalf("scramSHA256Verifier: %v", err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return setRolePasswordVerifier(ctx, tx, role, verifier)
		}); err != nil {
			t.Fatalf("setRolePasswordVerifier: %v", err)
		}

		var stored string
		if err := pool.QueryRow(ctx, `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, role).Scan(&stored); err == nil && stored != verifier {
			t.Fatalf("stored verifier differs from the one sent: PostgreSQL re-hashed it")
		}

		wrongErr := connect("wrong-" + password)
		if wrongErr == nil {
			t.Skip("the test server does not check passwords for this connection (trust authentication)")
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](wrongErr); !ok || pgErr.Code != "28P01" {
			t.Fatalf("login with a wrong password: %v, want 28P01", wrongErr)
		}
		if err := connect(password); err != nil {
			t.Fatalf("login with password %q: %v", password, err)
		}
	}
}

// A stored password with more iterations than this server computes is right
// when the database accepts it, and is otherwise left to the administrator.
func TestRestrictedPasswordWithManyIterations(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	db, err := New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	database := db.Pool.Config().ConnConfig.Database
	role, password := pgx.Identifier{dbrole.ForDatabase(dbrole.Tiles, database)}.Sanitize(), uuid.NewString()
	verifier, err := scramSHA256Verifier(password, maxSCRAMIterations+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), "CREATE ROLE "+role+" LOGIN; COMMENT ON ROLE "+role+" IS 'Skadia database role for "+database+"'; GRANT CONNECT ON DATABASE "+database+" TO "+role); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		return setRolePasswordVerifier(t.Context(), tx, dbrole.ForDatabase(dbrole.Tiles, database), verifier)
	}); err != nil {
		t.Fatal(err)
	}
	ensure := func(ctx context.Context, password string) (bool, error) {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid test URL")
		}
		u.User = url.UserPassword(dbrole.ForDatabase(dbrole.Tiles, database), password)
		return db.ensureRestrictedPassword(ctx, u.String(), dbrole.Tiles)
	}
	if applied, err := ensure(t.Context(), password); err != nil || !applied {
		t.Errorf("a password that is in place: %t, %v", applied, err)
	}
	if applied, err := ensure(t.Context(), uuid.NewString()); !errors.Is(err, errSCRAMIterations) || applied {
		t.Errorf("another password: %t, %v", applied, err)
	}
	var stored string
	if err := db.Pool.QueryRow(t.Context(), "SELECT rolpassword FROM pg_authid WHERE rolname=$1", dbrole.ForDatabase(dbrole.Tiles, database)).Scan(&stored); err != nil || stored != verifier {
		t.Errorf("the stored password changed: %v", err)
	}
}
