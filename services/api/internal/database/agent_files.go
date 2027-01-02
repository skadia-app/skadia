package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Limits of the files that the external accesses of an account have handed over
// and that are still stored.
const (
	MaxAgentFilesBytes = 500 << 20
	MaxAgentFiles      = 1000
)

// How long a file stays after it was handed over and after it was used. It stays
// longer while an entry that needs it is open, and goes when its access ends.
const (
	agentFileKept = 24 * time.Hour
	agentFileUsed = 15 * time.Minute
)

var (
	// ErrAgentFilesFull means that the account has to import stored files first.
	ErrAgentFilesFull = errors.New("the store for handed over files is full")
	// ErrAgentFileUnknown means that the access has no such file. It does not
	// tell whether anybody else has.
	ErrAgentFileUnknown = errors.New("file not found")
)

// AgentFile is a file that an external access handed over, unpacked.
type AgentFile struct {
	ID      string
	Hash    string // SHA-256 of the content
	Format  string
	Content []byte
}

// CheckUploadAccess checks the same account and key as storage, without
// holding any lock while the client transfers the file.
func (db *DB) CheckUploadAccess(ctx context.Context, userID, accessID string, right ImportRight) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		return CheckImportRightTx(ctx, tx, userID, accessID, right)
	})
}

// StoreAgentFile keeps a file for the access and returns its ID. The same content
// again keeps its ID and its place.
func (db *DB) StoreAgentFile(ctx context.Context, userID, accessID string, right ImportRight, file AgentFile) (id string, err error) {
	err = db.withImportOrigins(ctx, userID, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE agent_files SET expires_at = clock_timestamp() + $4
			WHERE user_id = $1 AND access_id = $2 AND content_hash = $3 RETURNING id::text`, userID, accessID, file.Hash, agentFileKept).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			id, err = insertAgentFileTx(ctx, tx, userID, accessID, file)
		}
		if err != nil {
			return err
		}
		return CheckImportRightTx(ctx, tx, userID, accessID, right)
	})
	if err != nil {
		return "", fmt.Errorf("store handed over file: %w", err)
	}
	return id, nil
}

func insertAgentFileTx(ctx context.Context, tx pgx.Tx, userID, accessID string, file AgentFile) (id string, err error) {
	if err := removeAgentFilesTx(ctx, tx, userID); err != nil {
		return "", err
	}
	var files, size int64
	if err := tx.QueryRow(ctx, `SELECT count(*), COALESCE(sum(size_bytes), 0)::bigint FROM agent_files WHERE user_id = $1`, userID).Scan(&files, &size); err != nil {
		return "", err
	}
	if files >= MaxAgentFiles || size+int64(len(file.Content)) > MaxAgentFilesBytes {
		return "", ErrAgentFilesFull
	}
	err = tx.QueryRow(ctx, `INSERT INTO agent_files (user_id, access_id, content_hash, format, content, expires_at)
		VALUES ($1, $2, $3, $4, $5, clock_timestamp() + $6) RETURNING id::text`, userID, accessID, file.Hash, file.Format, file.Content, agentFileKept).Scan(&id)
	return id, err
}

// AgentFile returns a file that the access handed over and can still use.
func (db *DB) AgentFile(ctx context.Context, userID, accessID, fileID string) (*AgentFile, error) {
	id, err := uuid.Parse(fileID)
	if err != nil {
		return nil, ErrAgentFileUnknown
	}
	fileID = id.String()
	return readAgentFile(ctx, db.Pool, `access_id = $3 AND expires_at > clock_timestamp()`, userID, fileID, accessID)
}

// ImportFile returns the file of a running attempt.
func (db *DB) ImportFile(ctx context.Context, userID string, attempt *ImportAttempt) (*AgentFile, error) {
	return readAgentFile(ctx, db.Pool, `content_hash = $3`, userID, attempt.FileID, attempt.FileHash)
}

func readAgentFile(ctx context.Context, q Querier, condition, userID, fileID string, arg any) (*AgentFile, error) {
	file := AgentFile{ID: fileID}
	err := q.QueryRow(ctx, `SELECT content_hash, format, content FROM agent_files WHERE user_id = $1 AND id = $2 AND `+condition, userID, fileID, arg).
		Scan(&file.Hash, &file.Format, &file.Content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAgentFileUnknown
	}
	if err != nil {
		return nil, fmt.Errorf("read handed over file: %w", err)
	}
	return &file, nil
}

// UseAgentFileTx returns a file of the access without its content.
// From now on the file only stays for a short time, or as long as entries need
// it.
func UseAgentFileTx(ctx context.Context, tx pgx.Tx, userID, accessID, fileID string) (file AgentFile, err error) {
	parsed, err := uuid.Parse(fileID)
	if err != nil {
		return AgentFile{}, ErrAgentFileUnknown
	}
	err = tx.QueryRow(ctx, `UPDATE agent_files SET expires_at = clock_timestamp() + $4
		WHERE user_id = $1 AND access_id = $2 AND id = $3 AND expires_at > clock_timestamp() RETURNING id::text, content_hash, format`, userID, accessID, parsed, agentFileUsed).
		Scan(&file.ID, &file.Hash, &file.Format)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentFile{}, ErrAgentFileUnknown
	}
	if err != nil {
		return AgentFile{}, fmt.Errorf("use handed over file: %w", err)
	}
	return file, nil
}

// RemoveAgentFiles removes the files of the account that nothing needs any more.
func (db *DB) RemoveAgentFiles(ctx context.Context, userID string) error {
	return db.withImportOrigins(ctx, userID, func(tx pgx.Tx) error { return removeAgentFilesTx(ctx, tx, userID) })
}

func removeAgentFilesTx(ctx context.Context, tx pgx.Tx, userID string) error {
	accesses, err := externalAccessesTx(ctx, tx, userID, nil)
	if err != nil {
		return err
	}
	active := []string{}
	for _, access := range accesses {
		if access.Status == "active" {
			active = append(active, access.ID)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM agent_files f WHERE user_id = $1 AND (expires_at <= clock_timestamp() OR access_id <> ALL($2::uuid[]))
		AND NOT EXISTS (SELECT 1 FROM agent_import_origins o WHERE o.user_id = $1 AND o.file_id = f.id)`, userID, active); err != nil {
		return fmt.Errorf("remove handed over files: %w", err)
	}
	return nil
}
