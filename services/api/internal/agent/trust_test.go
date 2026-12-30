package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func trustTestConfig() LLMConfig {
	return LLMConfig{
		BaseURL:       "https://llm.example.test/v1",
		APIKey:        "secret-key-value",
		Model:         "sample-model-a",
		BackendType:   model.LLMBackendOpenAI,
		ContextWindow: 32768,
	}
}

func mustIdentity(t *testing.T, cfg LLMConfig) ModelIdentity {
	t.Helper()
	id, err := ModelIdentityFor(cfg)
	if err != nil {
		t.Fatalf("ModelIdentityFor: %v", err)
	}
	return id
}

func TestModelIdentityIsStableAndOmitsSecrets(t *testing.T) {
	base := trustTestConfig()
	id := mustIdentity(t, base)
	if !ValidIdentityHash(id.Hash) {
		t.Fatalf("hash %q is not lowercase hex SHA-256", id.Hash)
	}
	if id.Label != "sample-model-a" {
		t.Fatalf("label = %q, want model name", id.Label)
	}
	if again := mustIdentity(t, base); again != id {
		t.Fatalf("identity not stable: %+v vs %+v", again, id)
	}
	if strings.Contains(id.Label, "llm.example.test") || strings.Contains(id.Label, base.APIKey) {
		t.Fatalf("label leaks host or key: %q", id.Label)
	}

	// Fields outside the identity do not change it.
	same := []func(*LLMConfig){
		func(c *LLMConfig) { c.APIKey = "another-secret" },
		func(c *LLMConfig) { c.APIKey = "" },
		func(c *LLMConfig) { c.ContextWindow = 4096 },
		func(c *LLMConfig) { c.BaseURL = "http://llm.example.test/v1" },
		func(c *LLMConfig) { c.BaseURL = "https://LLM.Example.Test/v1/" },
		func(c *LLMConfig) { c.Model = "  sample-model-a  " },
		func(c *LLMConfig) { c.BackendType = " OpenAI " },
	}
	for i, mutate := range same {
		cfg := base
		mutate(&cfg)
		if got := mustIdentity(t, cfg); got.Hash != id.Hash {
			t.Errorf("case %d: hash changed for a field outside the identity", i)
		}
	}

	// Each identity field changes the hash.
	differ := map[string]func(*LLMConfig){
		"model name": func(c *LLMConfig) { c.Model = "sample-model-b" },
		"host":       func(c *LLMConfig) { c.BaseURL = "https://other.example.test/v1" },
		"port":       func(c *LLMConfig) { c.BaseURL = "https://llm.example.test:8443/v1" },
		"path":       func(c *LLMConfig) { c.BaseURL = "https://llm.example.test/v2" },
		"backend":    func(c *LLMConfig) { c.BackendType = model.LLMBackendLlamaServer },
	}
	for name, mutate := range differ {
		cfg := base
		mutate(&cfg)
		if got := mustIdentity(t, cfg); got.Hash == id.Hash {
			t.Errorf("%s: hash did not change", name)
		}
	}
}

func TestModelIdentityFieldBoundariesDoNotCollide(t *testing.T) {
	a := mustIdentity(t, LLMConfig{BaseURL: "https://h.example.test/ab", Model: "c", BackendType: "openai"})
	b := mustIdentity(t, LLMConfig{BaseURL: "https://h.example.test/a", Model: "bc", BackendType: "openai"})
	if a.Hash == b.Hash {
		t.Fatal("shifting a boundary between path and model produced the same hash")
	}
}

func TestModelIdentityRejectsIncompleteConfig(t *testing.T) {
	for name, cfg := range map[string]LLMConfig{
		"no model":   {BaseURL: "https://llm.example.test/v1", BackendType: "openai"},
		"no backend": {BaseURL: "https://llm.example.test/v1", Model: "m"},
		"no host":    {BaseURL: "/v1", Model: "m", BackendType: "openai"},
		"bad url":    {BaseURL: "https://llm.example.test/%zz\x7f", Model: "m", BackendType: "openai"},
	} {
		_, err := ModelIdentityFor(cfg)
		if !errors.Is(err, ErrInvalidModelIdentity) {
			t.Errorf("%s: err = %v, want ErrInvalidModelIdentity", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "llm.example.test") {
			t.Errorf("%s: error leaks the host: %v", name, err)
		}
	}
}

func TestModelIdentityTruncatesLongLabel(t *testing.T) {
	cfg := trustTestConfig()
	cfg.Model = strings.Repeat("ä", maxModelLabelRunes+10)
	id := mustIdentity(t, cfg)
	if got := len([]rune(id.Label)); got != maxModelLabelRunes {
		t.Fatalf("label runes = %d, want %d", got, maxModelLabelRunes)
	}
	full := cfg
	full.Model = strings.Repeat("ä", maxModelLabelRunes+11)
	if mustIdentity(t, full).Hash == id.Hash {
		t.Fatal("hash must use the full model name, not the truncated label")
	}
}

func TestTrustLevelHelpers(t *testing.T) {
	for _, s := range []string{"ask", "auto_single", "auto_all"} {
		if _, ok := ParseTrustLevel(s); !ok {
			t.Errorf("ParseTrustLevel(%q) rejected", s)
		}
	}
	for _, s := range []string{"", "ASK", "auto", "always"} {
		if _, ok := ParseTrustLevel(s); ok {
			t.Errorf("ParseTrustLevel(%q) accepted", s)
		}
	}
	cases := []struct{ a, b, want TrustLevel }{
		{TrustAutoAll, TrustAutoSingle, TrustAutoSingle},
		{TrustAutoSingle, TrustAutoAll, TrustAutoSingle},
		{TrustAutoAll, TrustAutoAll, TrustAutoAll},
		{TrustAutoAll, TrustAsk, TrustAsk},
		{TrustAutoAll, "bogus", TrustAsk},
		{"bogus", TrustAutoSingle, TrustAsk},
	}
	for _, c := range cases {
		if got := MinTrustLevel(c.a, c.b); got != c.want {
			t.Errorf("MinTrustLevel(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
	for raw, want := range map[string]TrustLevel{
		"ask": TrustAsk, "auto_single": TrustAutoSingle, "auto_all": TrustAutoAll,
		" auto_all ": TrustAutoAll, "": TrustAsk, "everything": TrustAsk,
	} {
		if got := capLevelFromSetting(raw, false); got != want {
			t.Errorf("capLevelFromSetting(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := capLevelFromSetting("auto_all", true); got != TrustAsk {
		t.Errorf("encrypted cap = %q, want ask", got)
	}
}

// trustStoreFixture adapts both implementations to one contract test.
type trustStoreFixture struct {
	store      TrustStore
	newUser    func(t *testing.T) string
	newSession func(t *testing.T, userID string) string
	setCap     func(t *testing.T, raw string)
	clearCap   func(t *testing.T)
}

func runTrustStoreContract(t *testing.T, fx trustStoreFixture) {
	ctx := context.Background()
	userA := fx.newUser(t)
	userB := fx.newUser(t)
	cfgA := trustTestConfig()
	cfgB := trustTestConfig()
	cfgB.Model = "sample-model-b"
	idA := mustIdentity(t, cfgA)
	idB := mustIdentity(t, cfgB)

	t.Run("model levels", func(t *testing.T) {
		if lvl, err := fx.store.ModelLevel(ctx, userA, idA.Hash); err != nil || lvl != TrustAsk {
			t.Fatalf("unset level = %q, %v; want ask", lvl, err)
		}
		if err := fx.store.SetModelLevel(ctx, userA, idA, TrustAutoSingle); err != nil {
			t.Fatalf("set auto_single: %v", err)
		}
		if err := fx.store.SetModelLevel(ctx, userA, idB, TrustAutoAll); err != nil {
			t.Fatalf("set auto_all: %v", err)
		}
		if err := fx.store.SetModelLevel(ctx, userA, idA, TrustAutoAll); err != nil {
			t.Fatalf("update level: %v", err)
		}
		if lvl, _ := fx.store.ModelLevel(ctx, userA, idA.Hash); lvl != TrustAutoAll {
			t.Fatalf("updated level = %q, want auto_all", lvl)
		}
		rows, err := fx.store.ListModelLevels(ctx, userA)
		if err != nil || len(rows) != 2 {
			t.Fatalf("list = %d rows, %v; want 2", len(rows), err)
		}
		for _, row := range rows {
			if row.ModelLabel == "" || row.Level == "" || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
				t.Fatalf("incomplete row %+v", row)
			}
		}

		// ask deletes the row.
		if err := fx.store.SetModelLevel(ctx, userA, idB, TrustAsk); err != nil {
			t.Fatalf("set ask: %v", err)
		}
		if rows, _ := fx.store.ListModelLevels(ctx, userA); len(rows) != 1 || rows[0].IdentityHash != idA.Hash {
			t.Fatalf("after ask rows = %+v, want only model A", rows)
		}
		if err := fx.store.RemoveModelLevel(ctx, userA, idA.Hash); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if err := fx.store.RemoveModelLevel(ctx, userA, idA.Hash); err != nil {
			t.Fatalf("second remove must be a no-op: %v", err)
		}
		if rows, _ := fx.store.ListModelLevels(ctx, userA); len(rows) != 0 {
			t.Fatalf("after remove rows = %+v, want none", rows)
		}
	})

	t.Run("model levels reject bad input", func(t *testing.T) {
		if err := fx.store.SetModelLevel(ctx, userA, idA, "always"); !errors.Is(err, ErrInvalidTrustLevel) {
			t.Errorf("bad level err = %v", err)
		}
		if err := fx.store.SetModelLevel(ctx, userA, ModelIdentity{Hash: "abc", Label: "m"}, TrustAutoAll); !errors.Is(err, ErrInvalidModelIdentity) {
			t.Errorf("bad hash err = %v", err)
		}
		if err := fx.store.SetModelLevel(ctx, userA, ModelIdentity{Hash: idA.Hash, Label: "  "}, TrustAutoAll); !errors.Is(err, ErrInvalidModelIdentity) {
			t.Errorf("empty label err = %v", err)
		}
		if _, err := fx.store.ModelLevel(ctx, userA, strings.ToUpper(idA.Hash)); !errors.Is(err, ErrInvalidModelIdentity) {
			t.Errorf("uppercase hash err = %v", err)
		}
	})

	t.Run("model levels are per user", func(t *testing.T) {
		if err := fx.store.SetModelLevel(ctx, userA, idA, TrustAutoAll); err != nil {
			t.Fatalf("set A: %v", err)
		}
		if lvl, _ := fx.store.ModelLevel(ctx, userB, idA.Hash); lvl != TrustAsk {
			t.Fatalf("user B reads A's level %q", lvl)
		}
		if rows, _ := fx.store.ListModelLevels(ctx, userB); len(rows) != 0 {
			t.Fatalf("user B lists A's rows: %+v", rows)
		}
		if err := fx.store.RemoveModelLevel(ctx, userB, idA.Hash); err != nil {
			t.Fatalf("remove as B: %v", err)
		}
		if err := fx.store.SetModelLevel(ctx, userB, idA, TrustAsk); err != nil {
			t.Fatalf("ask as B: %v", err)
		}
		if lvl, _ := fx.store.ModelLevel(ctx, userA, idA.Hash); lvl != TrustAutoAll {
			t.Fatalf("B removed A's level, A now %q", lvl)
		}
		if err := fx.store.SetModelLevel(ctx, userB, idA, TrustAutoSingle); err != nil {
			t.Fatalf("set B: %v", err)
		}
		if lvl, _ := fx.store.ModelLevel(ctx, userA, idA.Hash); lvl != TrustAutoAll {
			t.Fatalf("B's write changed A's level to %q", lvl)
		}
	})

	t.Run("session state", func(t *testing.T) {
		sessA := fx.newSession(t, userA)
		state, err := fx.store.SessionState(ctx, userA, sessA)
		if err != nil || state.AutoConfirmIdentity != "" || state.ForeignContentSeenAt != nil {
			t.Fatalf("fresh session = %+v, %v; want empty", state, err)
		}
		if err := fx.store.SetSessionAutoConfirm(ctx, userA, sessA, idA.Hash); err != nil {
			t.Fatalf("set session grant: %v", err)
		}
		if err := fx.store.MarkForeignContentSeen(ctx, userA, sessA); err != nil {
			t.Fatalf("mark foreign: %v", err)
		}
		first, err := fx.store.SessionState(ctx, userA, sessA)
		if err != nil || first.AutoConfirmIdentity != idA.Hash || first.ForeignContentSeenAt == nil {
			t.Fatalf("session after updates = %+v, %v", first, err)
		}
		if err := fx.store.MarkForeignContentSeen(ctx, userA, sessA); err != nil {
			t.Fatalf("mark foreign again: %v", err)
		}
		again, _ := fx.store.SessionState(ctx, userA, sessA)
		if again.ForeignContentSeenAt == nil || !again.ForeignContentSeenAt.Equal(*first.ForeignContentSeenAt) {
			t.Fatalf("foreign marker moved: %v -> %v", first.ForeignContentSeenAt, again.ForeignContentSeenAt)
		}
		if err := fx.store.SetSessionAutoConfirm(ctx, userA, sessA, "not-a-hash"); !errors.Is(err, ErrInvalidModelIdentity) {
			t.Fatalf("bad session hash err = %v", err)
		}
		if err := fx.store.SetSessionAutoConfirm(ctx, userA, sessA, ""); err != nil {
			t.Fatalf("clear session grant: %v", err)
		}
		if cleared, _ := fx.store.SessionState(ctx, userA, sessA); cleared.AutoConfirmIdentity != "" || cleared.ForeignContentSeenAt == nil {
			t.Fatalf("clearing the grant must keep the foreign marker: %+v", cleared)
		}
	})

	t.Run("session state is per user", func(t *testing.T) {
		sessA := fx.newSession(t, userA)
		if _, err := fx.store.SessionState(ctx, userB, sessA); !errors.Is(err, ErrTrustSessionNotFound) {
			t.Fatalf("B reads A's session: err = %v", err)
		}
		if err := fx.store.SetSessionAutoConfirm(ctx, userB, sessA, idA.Hash); !errors.Is(err, ErrTrustSessionNotFound) {
			t.Fatalf("B grants in A's session: err = %v", err)
		}
		if err := fx.store.MarkForeignContentSeen(ctx, userB, sessA); !errors.Is(err, ErrTrustSessionNotFound) {
			t.Fatalf("B marks A's session: err = %v", err)
		}
		state, err := fx.store.SessionState(ctx, userA, sessA)
		if err != nil || state.AutoConfirmIdentity != "" || state.ForeignContentSeenAt != nil {
			t.Fatalf("A's session changed by B: %+v, %v", state, err)
		}
		for _, missing := range []string{uuid.NewString(), "not-a-uuid", ""} {
			if _, err := fx.store.SessionState(ctx, userA, missing); !errors.Is(err, ErrTrustSessionNotFound) {
				t.Errorf("session %q: err = %v, want not found", missing, err)
			}
			if err := fx.store.MarkForeignContentSeen(ctx, userA, missing); !errors.Is(err, ErrTrustSessionNotFound) {
				t.Errorf("mark session %q: err = %v, want not found", missing, err)
			}
		}
	})

	t.Run("instance cap", func(t *testing.T) {
		fx.clearCap(t)
		if lvl, err := fx.store.MaxAutoConfirmLevel(ctx); err != nil || lvl != TrustAutoSingle {
			t.Fatalf("default cap = %q, %v; want auto_single", lvl, err)
		}
		for raw, want := range map[string]TrustLevel{
			"auto_all": TrustAutoAll, "ask": TrustAsk, "auto_single": TrustAutoSingle, "unlimited": TrustAsk,
		} {
			fx.setCap(t, raw)
			if lvl, err := fx.store.MaxAutoConfirmLevel(ctx); err != nil || lvl != want {
				t.Errorf("cap %q = %q, %v; want %q", raw, lvl, err, want)
			}
		}
		// A lowered cap applies on the very next read.
		fx.setCap(t, "auto_all")
		_, _ = fx.store.MaxAutoConfirmLevel(ctx)
		fx.setCap(t, "ask")
		if lvl, _ := fx.store.MaxAutoConfirmLevel(ctx); lvl != TrustAsk {
			t.Fatalf("lowered cap not applied at once: %q", lvl)
		}
		fx.clearCap(t)
	})
}

func TestMemoryTrustStoreContract(t *testing.T) {
	store := NewMemoryTrustStore()
	runTrustStoreContract(t, trustStoreFixture{
		store:   store,
		newUser: func(*testing.T) string { return uuid.NewString() },
		newSession: func(_ *testing.T, userID string) string {
			id := uuid.NewString()
			store.AddSession(userID, id)
			return id
		},
		setCap:   func(_ *testing.T, raw string) { store.SetMaxAutoConfirmSetting(raw) },
		clearCap: func(*testing.T) { store.ClearMaxAutoConfirmSetting() },
	})
}

func TestPostgresTrustStoreContract(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	store := NewPostgresTrustStore(&database.DB{Pool: pool})

	// The cap key is instance-wide; restore whatever the test DB held.
	var prevValue string
	var prevEncrypted, hadPrev bool
	if err := pool.QueryRow(ctx, `SELECT value, encrypted FROM server_settings WHERE key = $1`,
		MaxAutoConfirmLevelSettingKey).Scan(&prevValue, &prevEncrypted); err == nil {
		hadPrev = true
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, MaxAutoConfirmLevelSettingKey)
		if hadPrev {
			_, _ = pool.Exec(ctx, `INSERT INTO server_settings (key, value, encrypted) VALUES ($1, $2, $3)`,
				MaxAutoConfirmLevelSettingKey, prevValue, prevEncrypted)
		}
	})

	fx := trustStoreFixture{
		store: store,
		newUser: func(t *testing.T) string {
			t.Helper()
			id := uuid.NewString()
			name := "trust-store-" + id[:8]
			if _, err := pool.Exec(ctx, `
				INSERT INTO users (id, username, email, email_verified, registration_source)
				VALUES ($1, $2, $3, true, 'test')
			`, id, name, name+"@example.com"); err != nil {
				t.Fatalf("insert user: %v", err)
			}
			t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id) })
			return id
		},
		newSession: func(t *testing.T, userID string) string {
			t.Helper()
			var id string
			if err := pool.QueryRow(ctx, `INSERT INTO chat_sessions (user_id) VALUES ($1) RETURNING id::text`, userID).Scan(&id); err != nil {
				t.Fatalf("insert session: %v", err)
			}
			return id
		},
		setCap: func(t *testing.T, raw string) {
			t.Helper()
			if _, err := pool.Exec(ctx, `
				INSERT INTO server_settings (key, value, encrypted) VALUES ($1, $2, false)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, encrypted = false
			`, MaxAutoConfirmLevelSettingKey, raw); err != nil {
				t.Fatalf("set cap: %v", err)
			}
		},
		clearCap: func(t *testing.T) {
			t.Helper()
			if _, err := pool.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, MaxAutoConfirmLevelSettingKey); err != nil {
				t.Fatalf("clear cap: %v", err)
			}
		},
	}
	runTrustStoreContract(t, fx)
	t.Run("instance cap from account", func(t *testing.T) {
		program, sw := strict.Open(t)
		live := NewPostgresTrustStore(&database.DB{Pool: program, Accounts: sw})
		account := dbaccount.As(t.Context(), fx.newUser(t))
		for _, want := range []TrustLevel{TrustAutoAll, TrustAsk, DefaultMaxAutoConfirmLevel} {
			if want == DefaultMaxAutoConfirmLevel {
				fx.clearCap(t)
			} else {
				fx.setCap(t, string(want))
			}
			if got, err := live.MaxAutoConfirmLevel(account); err != nil || got != want {
				t.Fatalf("cap %v: got %v, %v", want, got, err)
			}
		}
	})

	t.Run("a marked session is not written again", func(t *testing.T) {
		userID := uuid.NewString()
		name := "trust-mark-" + userID[:8]
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source)
			VALUES ($1, $2, $3, true, 'test')
		`, userID, name, name+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID) })
		var sessionID string
		if err := pool.QueryRow(ctx, `INSERT INTO chat_sessions (user_id) VALUES ($1) RETURNING id::text`, userID).Scan(&sessionID); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		rowVersion := func() string {
			t.Helper()
			var xmin string
			if err := pool.QueryRow(ctx, `SELECT xmin::text FROM chat_sessions WHERE id = $1`, sessionID).Scan(&xmin); err != nil {
				t.Fatalf("read row version: %v", err)
			}
			return xmin
		}
		if err := store.MarkForeignContentSeen(ctx, userID, sessionID); err != nil {
			t.Fatalf("mark: %v", err)
		}
		marked := rowVersion()
		if err := store.MarkForeignContentSeen(ctx, userID, sessionID); err != nil {
			t.Fatalf("mark again: %v", err)
		}
		if again := rowVersion(); again != marked {
			t.Fatalf("second mark rewrote the session row (xmin %s -> %s)", marked, again)
		}
	})

	t.Run("encrypted cap fails closed", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			INSERT INTO server_settings (key, value, encrypted) VALUES ($1, 'auto_all', true)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, encrypted = true
		`, MaxAutoConfirmLevelSettingKey); err != nil {
			t.Fatalf("set encrypted cap: %v", err)
		}
		if lvl, err := store.MaxAutoConfirmLevel(ctx); err != nil || lvl != TrustAsk {
			t.Fatalf("encrypted cap = %q, %v; want ask", lvl, err)
		}
	})

	t.Run("label is truncated to the column limit", func(t *testing.T) {
		userID := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source)
			VALUES ($1, $2, $3, true, 'test')
		`, userID, "trust-label-"+userID[:8], "trust-label-"+userID[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID) })
		id := ModelIdentity{Hash: strings.Repeat("c", 64), Label: strings.Repeat("m", maxModelLabelRunes+50)}
		if err := store.SetModelLevel(ctx, userID, id, TrustAutoSingle); err != nil {
			t.Fatalf("store long label: %v", err)
		}
		rows, err := store.ListModelLevels(ctx, userID)
		if err != nil || len(rows) != 1 || len([]rune(rows[0].ModelLabel)) != maxModelLabelRunes {
			t.Fatalf("rows = %+v, %v", rows, err)
		}
	})
}
