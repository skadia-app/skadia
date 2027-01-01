package auth

import (
	"fmt"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const (
	JWTAudience = "skadia-api"
	JWTIssuer   = "skadia"
	JWTExpiry   = 15 * time.Minute
)

// IssueJWT creates a signed HS256 JWT for the given user with custom claims.
// The token is valid as long as the account keeps the session generation.
func IssueJWT(userID string, isAdmin bool, emailVerified bool, mustChangePW bool, sessionGeneration int, secret []byte) (string, error) {
	now := time.Now()
	token, err := jwt.NewBuilder().
		Subject(userID).
		Issuer(JWTIssuer).
		Audience([]string{JWTAudience}).
		IssuedAt(now).
		NotBefore(now).
		Expiration(now.Add(JWTExpiry)).
		Claim("is_admin", isAdmin).
		Claim("email_verified", emailVerified).
		Claim("must_change_password", mustChangePW).
		Claim(middleware.SessionGenerationClaim, sessionGeneration).
		Build()
	if err != nil {
		return "", fmt.Errorf("build JWT: %w", err)
	}

	signed, err := jwt.Sign(token, jwt.WithKey(jwa.HS256(), secret))
	if err != nil {
		return "", fmt.Errorf("sign JWT: %w", err)
	}
	return string(signed), nil
}
