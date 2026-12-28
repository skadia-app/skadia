package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

var errLibraryPurgeStarted = errors.New("account deletion has started")

var uuidShapeRegex = regexp.MustCompile(
	`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`,
)

func (h *Handler) updateLibraryDir(w http.ResponseWriter, r *http.Request, userID string) {
	body, ok := httputil.DecodeJSON[struct {
		Name string `json:"library_dir_name"`
	}](w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(body.Name)
	if strings.ContainsRune(name, 0) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid library_dir_name", r.URL.Path)
		return
	}
	base := ""
	var dirs shadowfs.LibraryDirs
	if h.Config != nil {
		base = h.Config.LibraryBasePath
		dirs = h.Config.LibraryDirs
	}
	ctx := r.Context()
	status := "ok"
	var invalid string
	err := pgx.BeginTxFunc(ctx, h.DB.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// The unique index only catches exact spelling. Read a fresh snapshot after
		// the preceding assignment has committed, including changes to the old name.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, dbutil.AdvisoryLockKey("shadowfs:library-names")); err != nil {
			return err
		}
		var unchanged, claimed bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(library_dir_name, '') = $2, purge_started_at IS NOT NULL
			FROM users WHERE id = $1 FOR UPDATE`, userID, name).Scan(&unchanged, &claimed); err != nil {
			return err
		}
		if unchanged {
			return nil
		}
		if claimed {
			return errLibraryPurgeStarted
		}
		var err error
		status, invalid, err = checkLibraryDir(ctx, tx, dirs, base, userID, name)
		if err != nil || status != "ok" || invalid != "" {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE users SET library_dir_name=NULLIF($1,'') WHERE id=$2`, name, userID)
		return err
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		status = "library_dir_name_taken"
	} else if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "user not found", r.URL.Path)
		return
	} else if errors.Is(err, errLibraryPurgeStarted) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", errLibraryPurgeStarted.Error(), r.URL.Path)
		return
	} else if err != nil {
		slog.Error("update library directory", "reason", importdiag.LogReason(err))
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	if invalid != "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", invalid, r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": status})
}

func checkLibraryDir(ctx context.Context, tx pgx.Tx, dirs shadowfs.LibraryDirs, base, userID, name string) (status, invalid string, err error) {
	if name == "" {
		return "ok", "", nil
	}
	if dirs.Reserved(name) {
		return "library_dir_name_taken", "", nil
	}
	if strings.ContainsAny(name, "/\\") || len(name) > 100 || strings.Contains(name, "..") || name == "." || strings.HasPrefix(name, "_") {
		return "", "invalid library_dir_name", nil
	}
	if uuidShapeRegex.MatchString(name) {
		var clash bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.skadia_accounts WHERE id=$1 AND id<>$2)`, name, userID).Scan(&clash); err != nil {
			return "", "", err
		}
		if clash {
			return "library_dir_name_clashes_with_user_uuid", "", nil
		}
		return "", "library_dir_name must not be in UUID format", nil
	}
	taken, err := shadowfs.LibraryDirTaken(ctx, tx, base, userID, name)
	if err != nil {
		return "", "", err
	}
	if taken {
		return "library_dir_name_taken", "", nil
	}
	return "ok", "", nil
}
