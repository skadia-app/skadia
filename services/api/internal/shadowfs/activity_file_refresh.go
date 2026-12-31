package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type ActivityFileRefreshRequest struct {
	Pool               *pgxpool.Pool
	Settings           *settings.SettingsStore
	Renderer           *SchemaRenderer
	BasePath           string
	UserID             string
	ActivityID         string
	FileID             string
	SchemaOverride     string
	LibraryDirOverride string
}

type ActivityFilePathRender struct {
	FileID         string
	OldPath        string
	NewPath        string
	StorageBackend string
}

type activityFileRefreshRow struct {
	activityID, fileID, storageBackend, storagePath, fileName, userDir string
	hasSidecar                                                         bool
	format, source, sportType, subType, title, city, country           string
	startedAt                                                          time.Time
	distanceM, elevationGainM                                          float64
	elapsedTimeS                                                       int
	isElectric, isIndoor, isVirtual, isCommute                         bool
}

func RefreshActivityFilePath(ctx context.Context, req ActivityFileRefreshRequest) (bool, error) {
	rendered, err := RenderActivityFilePath(ctx, req)
	if err != nil {
		return false, err
	}
	if rendered.FileID == "" || rendered.StorageBackend != "local" || rendered.NewPath == rendered.OldPath {
		return false, nil
	}
	if req.BasePath == "" {
		return false, fmt.Errorf("shadowfs: activity refresh requires base path for local backend")
	}
	if err := ValidateRelPath(req.BasePath, rendered.NewPath); err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh target validation: %w", err)
	}
	if err := ValidateRelPath(req.BasePath, rendered.OldPath); err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh source validation: %w", err)
	}

	conn, err := req.Pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh acquire connection: %w", err)
	}
	defer conn.Release()

	lockName := "shadowfs:activity-refresh:" + rendered.FileID
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1)::bigint)`, lockName); err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh advisory lock: %w", err)
	}
	defer func() {
		if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext($1)::bigint)`, lockName); err != nil {
			slog.Warn("shadowfs: activity refresh advisory unlock failed", "file_id", rendered.FileID, "reason", importdiag.LogReason(err))
		}
	}()

	cmd, err := conn.Exec(ctx,
		`UPDATE user_files SET is_renaming = true, updated_at = NOW()
		 WHERE id = $1 AND user_id = $2 AND storage_backend = 'local' AND storage_path = $3`,
		rendered.FileID, req.UserID, rendered.OldPath)
	if err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh mark renaming: %w", err)
	}
	if cmd.RowsAffected() != 1 {
		return false, nil
	}
	clearRenaming := true
	defer func() {
		if clearRenaming {
			// The reset outlives a cancelled request and stays the work of
			// the account that owns the file.
			cleanupCtx, cancel := context.WithTimeout(dbaccount.Detach(ctx), 5*time.Second)
			defer cancel()
			if _, err := req.Pool.Exec(cleanupCtx,
				`UPDATE user_files SET is_renaming = false, updated_at = NOW()
				 WHERE id = $1 AND user_id = $2`,
				rendered.FileID, req.UserID); err != nil {
				slog.Warn("shadowfs: activity refresh clear is_renaming failed", "file_id", rendered.FileID, "reason", importdiag.LogReason(err))
			}
		}
	}()

	file := LocalFile{BasePath: req.BasePath, ID: rendered.FileID, UserID: req.UserID, Path: rendered.OldPath}
	if _, err := file.Relocate(ctx, req.Pool, rendered.NewPath, ""); err != nil {
		return false, fmt.Errorf("shadowfs: activity refresh: %w", err)
	}
	clearRenaming = false
	return true, nil
}

func RenderActivityFilePath(ctx context.Context, req ActivityFileRefreshRequest) (ActivityFilePathRender, error) {
	if req.Pool == nil {
		return ActivityFilePathRender{}, fmt.Errorf("shadowfs: activity refresh requires DB pool")
	}
	if req.UserID == "" {
		return ActivityFilePathRender{}, fmt.Errorf("shadowfs: activity refresh requires user_id")
	}
	if req.ActivityID == "" && req.FileID == "" {
		return ActivityFilePathRender{}, fmt.Errorf("shadowfs: activity refresh requires activity_id or file_id")
	}
	if req.Renderer == nil {
		req.Renderer = NewSchemaRenderer()
	}

	row, err := loadActivityFileRefreshRow(ctx, req.Pool, req.UserID, req.ActivityID, req.FileID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActivityFilePathRender{}, nil
	}
	if err != nil {
		return ActivityFilePathRender{}, err
	}
	if row.storageBackend != "local" {
		return ActivityFilePathRender{
			FileID:         row.fileID,
			OldPath:        row.storagePath,
			NewPath:        row.storagePath,
			StorageBackend: row.storageBackend,
		}, nil
	}

	schema := req.Renderer.DefaultSchema("activity")
	if req.SchemaOverride != "" {
		schema = req.SchemaOverride
	} else if req.Settings != nil {
		resolved, err := ResolveUserSchema(ctx, req.Pool, req.Settings, req.Renderer, req.UserID, "activity")
		if err != nil {
			return ActivityFilePathRender{}, fmt.Errorf("shadowfs: activity refresh resolve schema: %w", err)
		}
		schema = resolved
	}

	tags := ActivitySchemaTags(ActivitySchemaTagsInput{
		Format:         row.format,
		Source:         row.source,
		StartedAt:      row.startedAt,
		SportType:      row.sportType,
		SubType:        row.subType,
		Title:          row.title,
		City:           row.city,
		Country:        row.country,
		DistanceM:      row.distanceM,
		ElapsedTimeS:   row.elapsedTimeS,
		ElevationGainM: row.elevationGainM,
		IsElectric:     row.isElectric,
		IsIndoor:       row.isIndoor,
		IsVirtual:      row.isVirtual,
		IsCommute:      row.isCommute,
	})
	userDir := row.userDir
	if req.LibraryDirOverride != "" {
		userDir = req.LibraryDirOverride
	}
	ext := filepath.Ext(row.storagePath)
	rendered := req.Renderer.RenderPath("activity", schema, tags, ext)
	targetRel := filepath.Join(userDir, DirForType("activity"), rendered)
	if targetRel != row.storagePath && req.BasePath != "" {
		targetRel, err = freeName(ctx, req.Pool, req.BasePath, targetRel, row.storagePath)
		if err != nil {
			return ActivityFilePathRender{}, err
		}
	}
	return ActivityFilePathRender{
		FileID:         row.fileID,
		OldPath:        row.storagePath,
		NewPath:        targetRel,
		StorageBackend: row.storageBackend,
	}, nil
}

func loadActivityFileRefreshRow(ctx context.Context, pool *pgxpool.Pool, userID, activityID, fileID string) (activityFileRefreshRow, error) {
	titleSQL := activitytitle.DisplayTitleSQL("a")
	baseQuery := `
		SELECT a.id::text, uf.id::text, uf.storage_backend, uf.storage_path,
		       COALESCE(uf.file_name, ''), uf.has_sidecar,
		       COALESCE(u.library_dir_name, a.user_id::text) AS user_dir,
		       COALESCE(a.original_file_format, ''), COALESCE(a.source, ''),
		       a.started_at, a.sport_type, COALESCE(a.sub_type, ''),
		       ` + titleSQL + `,
		       COALESCE(a.start_city, ''), COALESCE(a.start_country, ''),
		       COALESCE(a.distance_m, 0), COALESCE(a.elapsed_time_s, 0),
		       COALESCE(a.elevation_gain_m, 0),
		       COALESCE(a.is_electric, false), COALESCE(a.is_indoor, false),
		       COALESCE(a.is_virtual, false), COALESCE(a.is_commute, false)
		FROM activities a
		JOIN user_files uf ON uf.id = a.file_id
		JOIN users u ON u.id = a.user_id
		WHERE a.user_id = $1 AND uf.user_id = a.user_id AND uf.file_type = 'activity' AND ` + database.ActiveFileSQL + ` AND `

	query := baseQuery + "a.id = $2"
	arg := activityID
	if activityID == "" {
		query = baseQuery + "uf.id = $2"
		arg = fileID
	}

	var row activityFileRefreshRow
	err := pool.QueryRow(ctx, query, userID, arg).Scan(
		&row.activityID, &row.fileID, &row.storageBackend, &row.storagePath,
		&row.fileName, &row.hasSidecar, &row.userDir,
		&row.format, &row.source, &row.startedAt, &row.sportType, &row.subType,
		&row.title, &row.city, &row.country, &row.distanceM, &row.elapsedTimeS,
		&row.elevationGainM, &row.isElectric, &row.isIndoor, &row.isVirtual, &row.isCommute,
	)
	return row, err
}
