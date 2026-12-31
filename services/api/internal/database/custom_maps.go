package database

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) ListCustomMaps(ctx context.Context, userID string) ([]model.CustomMap, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT cm.id, cm.user_id, cm.name, cm.description, cm.color, cm.is_visible, cm.sort_order,
		       cm.created_at, cm.updated_at,
		       COUNT(cmm.id) AS marker_count
		FROM custom_maps cm
		LEFT JOIN custom_map_markers cmm ON cmm.map_id = cm.id AND cmm.user_id = cm.user_id
		WHERE cm.user_id = $1
		GROUP BY cm.id
		ORDER BY cm.sort_order, cm.created_at
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	maps := make([]model.CustomMap, 0)
	for rows.Next() {
		var m model.CustomMap
		if err := rows.Scan(&m.ID, &m.UserID, &m.Name, &m.Description, &m.Color, &m.IsVisible,
			&m.SortOrder, &m.CreatedAt, &m.UpdatedAt, &m.MarkerCount); err != nil {
			return nil, err
		}
		maps = append(maps, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return maps, nil
}

func (db *DB) CreateCustomMap(ctx context.Context, userID, name, color string, description *string) (model.CustomMap, error) {
	var m model.CustomMap
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO custom_maps (user_id, name, description, color)
		VALUES ($1, $2, $3, $4)
		RETURNING id, user_id, name, description, color, is_visible, sort_order, created_at, updated_at
	`, userID, name, description, color).Scan(
		&m.ID, &m.UserID, &m.Name, &m.Description, &m.Color, &m.IsVisible,
		&m.SortOrder, &m.CreatedAt, &m.UpdatedAt,
	)
	return m, err
}

func (db *DB) UpdateCustomMap(ctx context.Context, id, userID string, req model.UpdateCustomMapRequest) (model.CustomMap, error) {
	var m model.CustomMap
	err := db.Pool.QueryRow(ctx, `
		UPDATE custom_maps
		SET name        = COALESCE($3, name),
		    description = COALESCE($4, description),
		    color       = COALESCE($5, color),
		    is_visible  = COALESCE($6, is_visible)
		WHERE id = $1 AND user_id = $2
		RETURNING id, user_id, name, description, color, is_visible, sort_order, created_at, updated_at
	`, id, userID, req.Name, req.Description, req.Color, req.IsVisible).Scan(
		&m.ID, &m.UserID, &m.Name, &m.Description, &m.Color, &m.IsVisible,
		&m.SortOrder, &m.CreatedAt, &m.UpdatedAt,
	)
	return m, err
}

// DeleteCustomMap returns the image files of the user's deleted markers for storage cleanup.
func (db *DB) DeleteCustomMap(ctx context.Context, id, userID string) ([]string, error) {
	var imageIDs []string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Lock the parent so marker inserts cannot slip in before the cascade.
		var mapID string
		err := tx.QueryRow(ctx, `
			SELECT id FROM custom_maps WHERE id = $1 AND user_id = $2 FOR UPDATE
		`, id, userID).Scan(&mapID)
		if err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `
			DELETE FROM custom_map_markers WHERE map_id = $1 AND user_id = $2 RETURNING image_file_id
		`, mapID, userID)
		if err != nil {
			return err
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowTo[*string])
		if err != nil {
			return err
		}
		for _, fileID := range deleted {
			if fileID != nil {
				imageIDs = append(imageIDs, *fileID)
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM custom_maps WHERE id = $1 AND user_id = $2`, mapID, userID)
		return err
	})
	return imageIDs, err
}

// customMapMarkerColumns lists the columns of a marker response in scan order.
const customMapMarkerColumns = `id, map_id, user_id, name, description, lat, lng, color, image_file_id, created_at, updated_at`

func scanCustomMapMarker(row pgx.Row, mk *model.CustomMapMarker, extra ...any) error {
	dest := []any{&mk.ID, &mk.MapID, &mk.UserID, &mk.Name, &mk.Description,
		&mk.Lat, &mk.Lng, &mk.Color, &mk.ImageFileID, &mk.CreatedAt, &mk.UpdatedAt}
	return row.Scan(append(dest, extra...)...)
}

func (db *DB) ListCustomMapMarkers(ctx context.Context, mapID, userID string) ([]model.CustomMapMarker, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+customMapMarkerColumns+`
		FROM custom_map_markers
		WHERE map_id = $1 AND user_id = $2
		ORDER BY created_at
	`, mapID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	markers := make([]model.CustomMapMarker, 0)
	for rows.Next() {
		var mk model.CustomMapMarker
		if err := scanCustomMapMarker(rows, &mk); err != nil {
			return nil, err
		}
		markers = append(markers, mk)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return markers, nil
}

// GetCustomMapMarker returns one marker of the user's map, or pgx.ErrNoRows.
func (db *DB) GetCustomMapMarker(ctx context.Context, id, mapID, userID string) (model.CustomMapMarker, error) {
	var mk model.CustomMapMarker
	err := scanCustomMapMarker(db.Pool.QueryRow(ctx, `
		SELECT `+customMapMarkerColumns+`
		FROM custom_map_markers
		WHERE id = $1 AND map_id = $2 AND user_id = $3
	`, id, mapID, userID), &mk)
	return mk, err
}

// CreateCustomMapMarker adds a marker to a map of the user, or returns
// pgx.ErrNoRows. The lock on the map waits for a running DeleteCustomMap, so
// that the marker is stored before the deletion or finds no map.
func (db *DB) CreateCustomMapMarker(ctx context.Context, mapID, userID string, req model.CreateMarkerRequest) (model.CustomMapMarker, error) {
	var mk model.CustomMapMarker
	err := scanCustomMapMarker(db.Pool.QueryRow(ctx, `
		INSERT INTO custom_map_markers (map_id, user_id, name, description, lat, lng, color)
		SELECT cm.id, cm.user_id, $3, $4, $5, $6, $7
		FROM custom_maps cm
		WHERE cm.id = $1 AND cm.user_id = $2
		FOR KEY SHARE
		RETURNING `+customMapMarkerColumns+`
	`, mapID, userID, req.Name, req.Description, req.Lat, req.Lng, req.Color), &mk)
	return mk, err
}

func (db *DB) UpdateCustomMapMarker(ctx context.Context, id, mapID, userID string, req model.UpdateMarkerRequest) (model.CustomMapMarker, error) {
	var mk model.CustomMapMarker
	err := scanCustomMapMarker(db.Pool.QueryRow(ctx, `
		UPDATE custom_map_markers
		SET name        = COALESCE($4, name),
		    description = COALESCE($5, description),
		    lat         = COALESCE($6, lat),
		    lng         = COALESCE($7, lng),
		    color       = CASE WHEN $9 THEN $8 ELSE color END
		WHERE id = $1 AND map_id = $2 AND user_id = $3
		RETURNING `+customMapMarkerColumns+`
	`, id, mapID, userID, req.Name, req.Description, req.Lat, req.Lng, req.Color.Value, req.Color.Set), &mk)
	return mk, err
}

// SetCustomMapMarkerImage points the marker at a stored file, or removes the
// image when fileID is nil. It returns the updated marker and the file the
// marker pointed at before, which the caller deletes from storage. The old
// value is read under a row lock, so concurrent replacements each get a
// distinct previous file. Returns pgx.ErrNoRows when the marker is not found.
func (db *DB) SetCustomMapMarkerImage(ctx context.Context, id, mapID, userID string, fileID *string) (model.CustomMapMarker, *string, error) {
	var mk model.CustomMapMarker
	var previous *string
	err := scanCustomMapMarker(db.Pool.QueryRow(ctx, `
		UPDATE custom_map_markers m
		SET image_file_id = $4
		FROM (
			SELECT image_file_id AS previous_file_id
			FROM custom_map_markers
			WHERE id = $1 AND map_id = $2 AND user_id = $3
			FOR UPDATE
		) old
		WHERE m.id = $1 AND m.map_id = $2 AND m.user_id = $3
		RETURNING `+customMapMarkerColumns+`, old.previous_file_id
	`, id, mapID, userID, fileID), &mk, &previous)
	return mk, previous, err
}

func (db *DB) DeleteCustomMapMarker(ctx context.Context, id, mapID, userID string) (*string, error) {
	var imageFileID *string
	err := db.Pool.QueryRow(ctx, `
		DELETE FROM custom_map_markers WHERE id = $1 AND map_id = $2 AND user_id = $3 RETURNING image_file_id
	`, id, mapID, userID).Scan(&imageFileID)
	return imageFileID, err
}
