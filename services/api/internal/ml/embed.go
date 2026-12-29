package ml

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// PhotoEmbeddingDim is the length of the vectors in activity_photos.clip_embedding.
const PhotoEmbeddingDim = 1152

// EmbedText returns the vector of a photo search text. It lies in the same
// space as the stored photo embeddings.
func (c *Client) EmbedText(ctx context.Context, text string) ([]float32, error) {
	if c == nil {
		return nil, errors.New("ml service is not configured")
	}
	raw, err := c.Post(ctx, "/embed/text", map[string]string{"text": text})
	if err != nil {
		return nil, err
	}
	var out struct {
		Embedding []float32 `json:"embedding"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode text embedding: %w", err)
	}
	if len(out.Embedding) != PhotoEmbeddingDim {
		return nil, fmt.Errorf("text embedding has %d dimensions, want %d", len(out.Embedding), PhotoEmbeddingDim)
	}
	return out.Embedding, nil
}
