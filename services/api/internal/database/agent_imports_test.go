package database

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func (f *importFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *importFixture) status(externalID string) ImportStatus {
	f.t.Helper()
	known, err := ImportStatuses(f.ctx, f.db.Pool, f.user, ImportRecording, "logbook", []string{externalID})
	if err != nil {
		f.t.Fatal(err)
	}
	return known[externalID]
}

// decide asks a run of its own what comes next.
func (f *importFixture) decide(origin string, right ImportRight, start bool) ImportStep {
	f.t.Helper()
	run, err := f.db.BeginImportRun(f.ctx, f.user)
	if err != nil || run == nil {
		f.t.Fatalf("run = %v, %v", run, err)
	}
	defer run.End()
	step, err := run.Decide(f.ctx, origin, right, start)
	if err != nil {
		f.t.Fatal(err)
	}
	return step
}

func (f *importFixture) end(attempt *ImportAttempt, outcome ImportOutcome) {
	f.t.Helper()
	if err := f.db.EndImportAttempt(f.ctx, f.user, attempt, outcome); err != nil {
		f.t.Fatal(err)
	}
}

// Every state is read from the stored facts, and only an entry for which nothing
// was created begins again.
func TestImportStates(t *testing.T) {
	f := newImportFixture(t)
	type stage struct {
		name  string
		reach func(origin string)
		want  ImportState
		again ImportState // after the entry was offered once more
	}
	createTarget := func(origin string) *ImportAttempt {
		attempt := f.begin(origin)
		if err := f.create(attempt, nil); err != nil {
			t.Fatal(err)
		}
		return attempt
	}
	complete := func(attempt *ImportAttempt) {
		f.exec(`UPDATE activities SET import_pending_hash = NULL, rule_unavailable_sources = '{}' WHERE id = $1`, attempt.TargetID)
		f.end(attempt, ImportOutcome{})
		f.decide(attempt.OriginID, nil, false)
	}
	closed := func(outcome ImportOutcome) func(string) {
		return func(origin string) { f.end(f.begin(origin), outcome) }
	}
	for _, s := range []stage{
		{"accepted", func(string) {}, ImportWaiting, ImportWaiting},
		{"begun", func(o string) { f.begin(o) }, ImportWaiting, ImportWaiting},
		{"created", func(o string) { createTarget(o) }, ImportFinishing, ImportFinishing},
		{"complete", func(o string) { complete(createTarget(o)) }, ImportCreated, ImportCreated},
		{"replaced by another source", func(o string) {
			attempt := createTarget(o)
			complete(attempt)
			f.exec(`UPDATE activities SET import_pending_hash = 'another file' WHERE id = $1`, attempt.TargetID)
		}, ImportCreated, ImportCreated},
		{"removed after that", func(o string) {
			attempt := createTarget(o)
			complete(attempt)
			f.exec(`DELETE FROM activities WHERE id = $1`, attempt.TargetID)
		}, ImportDeleted, ImportDeleted},
		{"removed before that", func(o string) {
			f.exec(`DELETE FROM activities WHERE id = $1`, createTarget(o).TargetID)
			f.decide(o, nil, true)
		}, ImportDeleted, ImportDeleted},
		{"broke off too often", func(o string) {
			createTarget(o)
			for range MaxImportAttempts {
				f.decide(o, nil, true)
			}
		}, ImportIncomplete, ImportIncomplete},
		{"completed by the user after that", func(o string) {
			attempt := createTarget(o)
			for range MaxImportAttempts {
				f.decide(o, nil, true)
			}
			f.exec(`UPDATE activities SET import_pending_hash = NULL WHERE id = $1`, attempt.TargetID)
		}, ImportCreated, ImportCreated},
		{"exists", closed(ImportOutcome{ExistingID: f.otherActivity()}), ImportExists, ImportExists},
		{"deleted before", closed(ImportOutcome{Reason: ImportDeleted}), ImportDeleted, ImportDeleted},
		{"similar", closed(ImportOutcome{Reason: ImportSimilar, SimilarID: uuid.NewString()}), ImportSimilar, ImportWaiting},
		{"failed", closed(ImportOutcome{Reason: ImportFailed, Detail: "unreadable"}), ImportFailed, ImportWaiting},
		{"gave up", func(o string) {
			for range MaxImportAttempts + 1 {
				f.decide(o, nil, true)
			}
		}, ImportFailed, ImportWaiting},
		{"without the right", func(o string) {
			f.decide(o, func(*ExternalAccess) bool { return false }, true)
		}, ImportCancelled, ImportWaiting},
	} {
		f.newRecording()
		origin := f.accept()
		name := f.external()
		s.reach(origin)
		if got := f.status(name); got.State != s.want {
			t.Errorf("%s: %+v, want %s", s.name, got, s.want)
		}
		var kept bool
		if err := f.owner.Pool.QueryRow(t.Context(), `SELECT file_id IS NOT NULL OR details IS NOT NULL FROM agent_import_origins WHERE id = $1`, origin).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if open := s.want == ImportWaiting || s.want == ImportFinishing; kept != open {
			t.Errorf("%s: details and file are kept: %v", s.name, kept)
		}
		if got := f.offer(name, s.again); got.Ignored {
			t.Errorf("%s: the same file was ignored", s.name)
		}
		// Now every entry has a file or a result, which another file never replaces.
		f.newRecording()
		if got := f.offer(name, s.again); !got.Ignored {
			t.Errorf("%s: another file = %+v", s.name, got)
		}
	}
}

// external is the ID of the entry that was accepted last.
func (f *importFixture) external() string {
	var id string
	if err := f.owner.Pool.QueryRow(f.t.Context(), `SELECT external_id FROM agent_import_origins WHERE user_id = $1 ORDER BY accepted_at DESC LIMIT 1`, f.user).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *importFixture) otherActivity() (id string) {
	f.t.Helper()
	if err := f.owner.Pool.QueryRow(f.t.Context(), `INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', $2) RETURNING id`,
		f.user, time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC)).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// What has begun goes on without the access, but not while the account is
// deactivated. What still waits ends with either.
func TestImportsAfterAccessOrAccountEnded(t *testing.T) {
	for _, c := range []struct {
		name         string
		end, restore string
	}{
		{"access", `DELETE FROM agent_accesses WHERE user_id = $1`, ""},
		{"key", `UPDATE user_api_keys SET revoked_at = now() WHERE user_id = $1`, ""},
		{"password reset", `UPDATE users SET must_change_password = true WHERE id = $1`, ""},
		{"account", `UPDATE users SET is_active = false WHERE id = $1`, `UPDATE users SET is_active = true WHERE id = $1`},
		{"marked account", `UPDATE users SET deleted_at = now() WHERE id = $1`, `UPDATE users SET deleted_at = NULL WHERE id = $1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newImportFixture(t)
			begun := f.accept()
			if err := f.create(f.begin(begun), nil); err != nil {
				t.Fatal(err)
			}
			f.newRecording()
			waiting := f.accept()
			f.exec(c.end, f.user)
			if step := f.decide(waiting, nil, true); step.Attempt != nil || f.status("2").State != ImportCancelled {
				t.Errorf("waiting entry: %+v, %+v", step, f.status("2"))
			}
			step := f.decide(begun, nil, true)
			if c.restore != "" {
				if step.Attempt != nil {
					t.Error("an attempt began for the account")
				}
				f.exec(c.restore, f.user)
				step = f.decide(begun, nil, true)
			}
			if step.Attempt == nil || step.Attempt.TargetID == "" || f.status("1").State != ImportFinishing {
				t.Errorf("begun entry: %+v, %+v", step, f.status("1"))
			}
		})
	}
}

// Two programs of an account take the same entry at the same time.
func TestAcceptSameEntryAtOnce(t *testing.T) {
	f := newImportFixture(t)
	first := f.access
	f.newAccess()
	accesses := []string{first, f.access}
	for range 20 {
		f.newRecording()
		name := uuid.NewString()
		calls := make([]func() error, len(accesses))
		states := make([]ImportState, len(accesses))
		for i, access := range accesses {
			f.access = access
			entry := ImportEntry{ExternalID: name, FileID: f.file()}
			calls[i] = func() error {
				return f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
					got, err := AcceptRecordingsTx(f.ctx, tx, f.user, access, "logbook", []ImportEntry{entry})
					if err == nil {
						states[i] = got[0].State
					}
					return err
				})
			}
		}
		for _, err := range together(calls...) {
			if err != nil {
				t.Fatal(err)
			}
		}
		var rows int
		if err := f.owner.Pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_import_origins WHERE user_id = $1 AND external_id = $2`, f.user, name).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || !slices.Equal(states, []ImportState{ImportWaiting, ImportWaiting}) {
			t.Fatalf("%d rows, %v", rows, states)
		}
	}
}

func TestAcceptRejectsSingleEntries(t *testing.T) {
	f := newImportFixture(t)
	mine := f.file()
	_, stranger := userTestDB(t)
	g := *f
	g.user, g.ctx = stranger, dbaccount.As(t.Context(), stranger)
	g.newAccess()
	foreign := g.file()
	f.newAccess() // another access of the same account
	entry := func(name, file string) ImportEntry { return ImportEntry{ExternalID: name, FileID: file} }
	entries := []ImportEntry{
		entry("other access", mine), entry("other account", foreign), entry("unknown", uuid.NewString()), entry("no ID", "x' OR true"),
		entry("", f.file()), entry("two\nlines", f.file()), entry(strings.Repeat("x", 201), f.file()), entry("nul\x00", f.file()),
		entry("good", "urn:uuid:"+f.file()), entry("good", f.file()),
		{ExternalID: "nul in a text", FileID: f.file(), Details: ImportDetails{Title: "a\x00b"}},
		{ExternalID: "no tag ID", FileID: f.file(), Details: ImportDetails{TagIDs: []string{"Ferry"}}},
	}
	var got []ImportAcceptance
	if err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) (err error) {
		got, err = AcceptRecordingsTx(f.ctx, tx, f.user, f.access, "logbook", entries)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []error{ErrAgentFileUnknown, ErrAgentFileUnknown, ErrAgentFileUnknown, ErrAgentFileUnknown,
		ErrImportEntryName, ErrImportEntryName, ErrImportEntryName, ErrImportEntryName, nil, ErrImportEntryTwice, ErrImportDetails, ErrImportDetails}
	for i := range want {
		if !errors.Is(got[i].Err, want[i]) || (got[i].State == ImportWaiting) != (want[i] == nil) {
			t.Errorf("%q: %+v, want %v", entries[i].ExternalID, got[i], want[i])
		}
	}
	for name, want := range map[string]ImportSource{" Logbook ": "logbook", "Ärzteblatt": "ärzteblatt", "": "", "a\tb": "", "\xff": "", strings.Repeat("ä", 65): ""} {
		if got, err := NewImportSource(name); got != want || (err == nil) != (want != "") {
			t.Errorf("source %q = %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestAgentFiles(t *testing.T) {
	f := newImportFixture(t)
	left := func() (n int) {
		t.Helper()
		if err := f.db.RemoveAgentFiles(f.ctx, f.user); err != nil {
			t.Fatal(err)
		}
		if err := f.owner.Pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_files WHERE user_id = $1`, f.user).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := func(id string) (d time.Duration) {
		t.Helper()
		var at time.Time
		if err := f.owner.Pool.QueryRow(t.Context(), `SELECT expires_at FROM agent_files WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return time.Until(at).Round(time.Minute)
	}
	expire := func() { f.exec(`UPDATE agent_files SET expires_at = now() WHERE user_id = $1`, f.user) }

	file := f.file()
	if deadline(file) != agentFileKept {
		t.Errorf("a new file stays for %s", deadline(file))
	}
	first, second := f.accept(), f.accept()
	if deadline(file) != agentFileUsed {
		t.Errorf("a used file stays for %s", deadline(file))
	}
	if again := f.file(); again != file || deadline(file) != agentFileKept {
		t.Errorf("the same content again = %s for %s, want %s", again, deadline(file), file)
	}

	// Two entries need the file, and it stays until both are settled.
	expire()
	if _, err := f.db.AgentFile(f.ctx, f.user, f.access, file); !errors.Is(err, ErrAgentFileUnknown) {
		t.Errorf("expired file: %v", err)
	}
	if left() != 1 {
		t.Fatal("a needed file was removed")
	}
	f.end(f.begin(first), ImportOutcome{Reason: ImportFailed})
	attempt := f.begin(second)
	if content, err := f.db.ImportFile(f.ctx, f.user, attempt); left() != 1 || err != nil || string(content.Content) != "content" {
		t.Errorf("file of the second entry: %v, %v", content, err)
	}
	f.end(attempt, ImportOutcome{Reason: ImportFailed})
	if left() != 0 {
		t.Error("the file stayed after both entries were settled")
	}

	// It goes with its access, before its time.
	f.file()
	if left() != 1 {
		t.Error("an unused file was removed")
	}
	if _, err := f.db.EndExternalAccess(f.ctx, f.user, f.access); err != nil {
		t.Fatal(err)
	}
	if left() != 0 {
		t.Error("the file outlived its access")
	}
	if _, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, nil, AgentFile{Hash: f.recording.FileHash, Format: "fit", Content: []byte("x")}); !errors.Is(err, ErrImportAccessEnded) || left() != 0 {
		t.Errorf("file of an ended access: %v", err)
	}
	f.newAccess()
	if _, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, func(*ExternalAccess) bool { return false }, AgentFile{Hash: f.recording.FileHash, Format: "fit", Content: []byte("x")}); !errors.Is(err, ErrImportAccessEnded) || left() != 0 {
		t.Errorf("file without the right: %v", err)
	}
}

// The limits hold exactly, also for several uploads at the same time.
func TestAgentFilesLimits(t *testing.T) {
	f := newImportFixture(t)
	store := func(size int) error {
		f.newRecording()
		hash := f.recording.FileHash
		_, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, nil, AgentFile{Hash: hash, Format: "fit", Content: make([]byte, size)})
		return err
	}
	f.exec(`INSERT INTO agent_files (user_id, access_id, content_hash, format, content, expires_at)
		SELECT $1, $2, lpad(to_hex(n), 64, '0'), 'fit', '', now() + interval '1 hour' FROM generate_series(1, $3) n`, f.user, f.access, MaxAgentFiles-2)
	calls := make([]func() error, 6)
	for i := range calls {
		f.newRecording()
		file := AgentFile{Hash: f.recording.FileHash, Format: "fit", Content: []byte("x")}
		calls[i] = func() error {
			_, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, nil, file)
			return err
		}
	}
	full := 0
	for _, err := range together(calls...) {
		if errors.Is(err, ErrAgentFilesFull) {
			full++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if full != len(calls)-2 {
		t.Errorf("%d of %d were refused, want all but 2", full, len(calls))
	}
	// Expired files make room.
	f.exec(`UPDATE agent_files SET expires_at = now() WHERE user_id = $1`, f.user)
	if err := store(1); err != nil {
		t.Errorf("after the others expired: %v", err)
	}
	const large = 100 << 20
	for i := range 4 {
		if err := store(large); err != nil {
			t.Fatalf("large file %d: %v", i, err)
		}
	}
	if err := store(large); !errors.Is(err, ErrAgentFilesFull) {
		t.Errorf("beyond the size: %v", err)
	}
	if err := store(large - 1); err != nil {
		t.Errorf("up to the size: %v", err)
	}
}

func TestForEachAgentImportAccount(t *testing.T) {
	f := newImportFixture(t)
	seen := func() bool {
		t.Helper()
		found := false
		if err := f.db.ForEachAgentImportAccount(t.Context(), func(_ context.Context, user string) error {
			found = found || user == f.user
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if seen() {
		t.Error("an account without files or entries was visited")
	}
	origin := f.accept()
	f.exec(`UPDATE users SET is_active = false WHERE id = $1`, f.user)
	if !seen() {
		t.Error("a deactivated account with an open entry was not visited")
	}
	f.decide(origin, nil, true)
	if !seen() {
		t.Error("an account with a file was not visited")
	}
	f.exec(`DELETE FROM agent_files WHERE user_id = $1`, f.user)
	if seen() {
		t.Error("an account with settled entries only was visited")
	}
}

func TestAgentImportDue(t *testing.T) {
	f := newImportFixture(t)
	check := func(want bool) {
		t.Helper()
		if due, err := f.db.AgentImportDue(f.ctx, f.user); err != nil || due != want {
			t.Fatalf("due=%v, %v", due, err)
		}
	}
	check(false)
	first := f.accept()
	check(true)
	if err := f.create(f.begin(first), nil); err != nil {
		t.Fatal(err)
	}
	f.newRecording()
	f.begin(f.accept())
	f.exec("UPDATE users SET is_active=false WHERE id=$1", f.user)
	check(false)
	if f.status("1").State != ImportFinishing || f.status("2").State != ImportCancelled {
		t.Fatal(f.status("1"), f.status("2"))
	}
	f.exec("UPDATE users SET is_active=true WHERE id=$1", f.user)
	check(true)
}
