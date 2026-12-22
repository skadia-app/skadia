package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

func TestScanExistingStravaMediaCountsStoredPhotos(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	h := &Handler{DB: &database.DB{Pool: pool}}

	storePhoto := func(userID, content string) {
		sum := sha256.Sum256([]byte(content))
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos (user_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, 'photo.jpg', 'image/jpeg', $2, $3)`,
			userID, len(content), hex.EncodeToString(sum[:])); err != nil {
			t.Fatalf("insert photo: %v", err)
		}
	}
	var users [2]string
	for i := range users {
		users[i] = uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			users[i], "strava-scan-"+users[i][:8], "strava-scan-"+users[i][:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, users[i])
		})
	}

	dir := t.TempDir()
	for name, content := range map[string]string{
		"stored.jpg":    "first photo",
		"same-size.jpg": "other photo",
		"longer.jpg":    "a much longer photo",
		"foreign.jpg":   "someone else's photo",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	csv := "Media Filename\nstored.jpg\nsame-size.jpg\nlonger.jpg\nforeign.jpg\nmissing.jpg\n../outside.jpg\n"
	if err := os.WriteFile(filepath.Join(dir, "media.csv"), []byte(csv), 0o644); err != nil {
		t.Fatal(err)
	}
	src := strava.NewDirSource(dir)

	scan := func(want int) {
		t.Helper()
		got, err := scanExistingStravaMedia(ctx, h, users[0], src)
		if err != nil || got != want {
			t.Fatalf("scanExistingStravaMedia = %d, %v; want %d", got, err, want)
		}
	}
	scan(0)
	storePhoto(users[0], "first photo")
	storePhoto(users[1], "someone else's photo")
	scan(1)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := scanExistingStravaMedia(canceled, h, users[0], src); err == nil {
		t.Fatal("canceled scan reported a count")
	}
}
