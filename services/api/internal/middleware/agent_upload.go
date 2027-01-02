package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// UploadGrant is valid for one credential, even across processes.
type UploadGrant struct {
	User, Access, Key string
	Expires           time.Time
}

type uploadKey struct{}

func UploadFrom(ctx context.Context) UploadGrant {
	grant, _ := ctx.Value(uploadKey{}).(UploadGrant)
	return grant
}

func uploadMAC(secret []byte, message string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("skadia-file-upload-v1\x00"))
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

func SignUpload(secret []byte, grant UploadGrant) string {
	message := strings.Join([]string{grant.User, grant.Access, grant.Key, strconv.FormatInt(grant.Expires.Unix(), 10)}, ".")
	return message + "." + base64.RawURLEncoding.EncodeToString(uploadMAC(secret, message))
}

func parseUpload(secret []byte, token string) (UploadGrant, bool) {
	if len(secret) == 0 || len(token) > 200 {
		return UploadGrant{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 5 {
		return UploadGrant{}, false
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(parts[4])
	if err != nil || !hmac.Equal(signature, uploadMAC(secret, strings.Join(parts[:4], "."))) {
		return UploadGrant{}, false
	}
	for _, id := range parts[:3] {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id {
			return UploadGrant{}, false
		}
	}
	seconds, err := strconv.ParseInt(parts[3], 10, 64)
	expires := time.Unix(seconds, 0)
	return UploadGrant{parts[0], parts[1], parts[2], expires}, err == nil && expires.After(time.Now())
}

// FileUploadOnly authenticates the signature before reading anything. The
// handler checks the account, key and rights before and after the transfer.
func FileUploadOnly(secret []byte) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Upload ")
			grant, valid := parseUpload(secret, token)
			if !ok || !valid || len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("X-API-Key")) != 0 {
				writeJSONError(w, http.StatusUnauthorized, "invalid_upload_token")
				return
			}
			ctx := context.WithValue(r.Context(), uploadKey{}, grant)
			ctx = context.WithValue(ctx, UserIDKey, grant.User)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
