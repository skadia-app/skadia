package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

var searchPhotosInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Visual content search query"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 50, "default": 10}
  },
  "required": ["query"],
  "additionalProperties": false
}`)

func SearchPhotosByContentTool() *Tool {
	return &Tool{
		Name:        "search_photos_by_content",
		Group:       GroupDocumentsPhotos,
		Rights:      rightsIn(agent.ScopePhotos),
		ForeignText: ForeignTextExternal,
		Description: "Search the user's activity photos by visual content using text embeddings. Returns the closest photos, best first, even if none shows the subject. similarity only orders them and is normally low.",
		InputSchema: searchPhotosInputSchema,
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		IsUserOwned: true,
		ExecuteRead: executeSearchPhotosByContent,
		RequiredCapabilities: []string{
			capabilities.KeyPhotoEmbeddings,
		},
	}
}

func executeSearchPhotosByContent(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	if _, err := readonlyPool(deps); err != nil {
		return nil, fmt.Errorf("search_photos_by_content: %w", err)
	}
	var req struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse search_photos_by_content args: %w", err)
	}
	if req.Query == "" {
		return nil, fmt.Errorf("search_photos_by_content requires query")
	}
	if req.Limit <= 0 {
		req.Limit = 10
	}
	if req.Limit > 50 {
		req.Limit = 50
	}

	var indexedCount int
	if err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM activity_photos
			WHERE user_id = $1 AND clip_embedding IS NOT NULL
		`, userID).Scan(&indexedCount)
	}); err != nil {
		return nil, err
	}
	if indexedCount == 0 {
		return map[string]any{"query": req.Query, "photos": []map[string]any{}, "count": 0, "reason": "not_indexed"}, nil
	}

	embedding, err := deps.ML.EmbedText(ctx, req.Query)
	if err != nil {
		return nil, fmt.Errorf("embed photo query: %w", err)
	}

	photos := make([]map[string]any, 0, req.Limit)
	if err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT ap.id::text,
			       COALESCE(ap.activity_id::text, ''),
			       COALESCE(ap.file_id::text, ''),
			       ap.lat,
			       ap.lng,
			       ap.taken_at::date,
			       nearest.similarity,
			       `+activityTitleSQL("a")+`
			FROM (`+database.NearestPhotosSQL+`) nearest
			JOIN activity_photos ap ON ap.id = nearest.id
			LEFT JOIN activities a ON a.id = ap.activity_id AND a.user_id = ap.user_id
			ORDER BY nearest.similarity DESC, ap.id
		`, userID, database.VectorLiteral(embedding), req.Limit)
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var id, activityID, fileID string
			var activityTitle []string
			var lat, lng *float64
			var takenAt *time.Time
			var similarity float64
			if err := rows.Scan(&id, &activityID, &fileID, &lat, &lng, &takenAt, &similarity, &activityTitle); err != nil {
				return err
			}
			photo := map[string]any{
				"id":             id,
				"activity_id":    emptyStringNil(activityID),
				"file_id":        emptyStringNil(fileID),
				"lat":            lat,
				"lng":            lng,
				"date":           isoDate(takenAt),
				"similarity":     math.Round(similarity*1000) / 1000,
				"activity_title": readActivityTitle(activityTitle[0], activityTitle[1]),
			}
			photos = append(photos, photo)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	return map[string]any{"query": req.Query, "photos": photos, "count": len(photos)}, nil
}

func isoDate(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

func emptyStringNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}
