package middleware

import (
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestAgentUploadGrant(t *testing.T) {
	secret := []byte("synthetic signing key")
	grant := UploadGrant{uuid.NewString(), uuid.NewString(), uuid.NewString(), time.Now().Add(time.Hour).Truncate(time.Second)}
	signed := SignUpload(secret, grant)
	if got, ok := parseUpload(secret, signed); !ok || got != grant {
		t.Fatal("valid token refused")
	}
	if _, ok := parseUpload([]byte("other"), signed); ok {
		t.Fatal("different installation")
	}
	grant.Expires = time.Now().Add(-time.Second)
	if _, ok := parseUpload(secret, SignUpload(secret, grant)); ok {
		t.Fatal("expired token")
	}
}
