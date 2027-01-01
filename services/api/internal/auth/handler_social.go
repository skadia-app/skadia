package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// --- OAuth2 Config Builders ---

func (h *Handler) stravaOAuthConfig(frontendURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     h.Settings.Get("social.strava_client_id").Value,
		ClientSecret: h.Settings.Get("social.strava_client_secret").Value,
		Endpoint: oauth2.Endpoint{
			AuthURL:  "https://www.strava.com/oauth/authorize",
			TokenURL: "https://www.strava.com/oauth/token",
		},
		RedirectURL: frontendURL + "/api/v1/auth/social/strava/callback",
		Scopes:      []string{"read"},
	}
}

func (h *Handler) googleOAuthConfig(frontendURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     h.Settings.Get("social.google_client_id").Value,
		ClientSecret: h.Settings.Get("social.google_client_secret").Value,
		Endpoint:     google.Endpoint,
		RedirectURL:  frontendURL + "/api/v1/auth/social/google/callback",
		Scopes:       []string{"openid", "email", "profile"},
	}
}

func (h *Handler) socialProviderConfigured(provider string) bool {
	if h == nil || h.Settings == nil || h.Config == nil {
		return false
	}
	switch provider {
	case "strava":
		return h.Settings.Get("social.strava_client_id").Value != "" &&
			h.Settings.Get("social.strava_client_secret").Value != ""
	case "google":
		return h.Settings.Get("social.google_client_id").Value != "" &&
			h.Settings.Get("social.google_client_secret").Value != ""
	default:
		return false
	}
}

// --- Handlers ---

// SocialLogin handles GET /auth/social/{provider}.
// Redirects the browser to the provider's OAuth consent page.
func (h *Handler) SocialLogin(w http.ResponseWriter, r *http.Request) {
	frontendURL, urlErr := h.Settings.AppURL()
	if urlErr != nil {
		w.Header().Set("Retry-After", "5")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
		return
	}

	provider := chi.URLParam(r, "provider")

	var oauthCfg *oauth2.Config
	switch provider {
	case "strava":
		if !h.socialProviderConfigured("strava") {
			httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "provider not configured"})
			return
		}
		oauthCfg = h.stravaOAuthConfig(frontendURL)
	case "google":
		if !h.socialProviderConfigured("google") {
			httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "provider not configured"})
			return
		}
		oauthCfg = h.googleOAuthConfig(frontendURL)
	default:
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "unknown provider"})
		return
	}

	// Generate CSRF state token and store in cookie.
	state, err := GenerateToken()
	if err != nil {
		slog.Error("generate oauth state failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	h.setAppURLCookie(w, oauthStateCookie(state))

	// Remember the interface language chosen before sign-in so a newly created
	// account starts in it. Unsupported values are ignored: the redirect flow
	// has no way to show an API error. A leftover cookie from an earlier attempt
	// is cleared so it cannot leak into this one.
	if locale := r.URL.Query().Get("locale"); model.IsSupportedUserLocale(locale) {
		h.setAppURLCookie(w, socialLocaleCookie(locale))
	} else {
		h.setAppURLCookie(w, socialLocaleCookie("").cleared())
	}

	url := oauthCfg.AuthCodeURL(state)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// SocialCallback handles GET /auth/social/{provider}/callback.
// Exchanges the OAuth code for tokens, gets/creates the user, and redirects
// to the frontend with a short-lived auth code.
func (h *Handler) SocialCallback(w http.ResponseWriter, r *http.Request) {
	frontendURL, urlErr := h.Settings.AppURL()
	if urlErr != nil {
		w.Header().Set("Retry-After", "5")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
		return
	}

	// Clear state cookie immediately — r.Cookie() reads from the request (unaffected
	// by Set-Cookie on the response), so clearing first is safe and ensures cleanup
	// on all code paths including errors.
	h.setAppURLCookie(w, oauthStateCookie("").cleared())

	var initialLocale string
	if c, err := r.Cookie(socialLocaleCookieName); err == nil && model.IsSupportedUserLocale(c.Value) {
		initialLocale = c.Value
	}
	h.setAppURLCookie(w, socialLocaleCookie("").cleared())

	provider := chi.URLParam(r, "provider")

	// Validate CSRF state.
	stateCookie, err := r.Cookie("oauth_state")
	if err != nil || stateCookie.Value == "" {
		h.socialError(w, r, frontendURL, "invalid_state")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(stateCookie.Value)) != 1 {
		h.socialError(w, r, frontendURL, "invalid_state")
		return
	}

	// Check for error from provider (e.g. user denied consent).
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		slog.Warn("OAuth error from provider", "provider", provider, "error", errParam)
		h.socialError(w, r, frontendURL, "provider_error")
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		h.socialError(w, r, frontendURL, "missing_code")
		return
	}

	// Resolve OAuth config.
	var oauthCfg *oauth2.Config
	switch provider {
	case "strava":
		if !h.socialProviderConfigured("strava") {
			h.socialError(w, r, frontendURL, "unknown_provider")
			return
		}
		oauthCfg = h.stravaOAuthConfig(frontendURL)
	case "google":
		if !h.socialProviderConfigured("google") {
			h.socialError(w, r, frontendURL, "unknown_provider")
			return
		}
		oauthCfg = h.googleOAuthConfig(frontendURL)
	default:
		h.socialError(w, r, frontendURL, "unknown_provider")
		return
	}

	// Exchange authorization code for access/refresh tokens.
	token, err := oauthCfg.Exchange(r.Context(), code)
	if err != nil {
		slog.Error("OAuth token exchange failed", "provider", provider, "error", err)
		h.socialError(w, r, frontendURL, "exchange_failed")
		return
	}

	// Fetch user profile from the provider.
	providerID, providerEmail, providerEmailVerified, username, err := h.fetchProviderProfile(r.Context(), provider, token)
	if err != nil {
		slog.Error("fetch provider profile failed", "provider", provider, "error", err)
		h.socialError(w, r, frontendURL, "profile_failed")
		return
	}

	// Get or create user (handles email collision internally).
	isActive, seeder := socialUserCreationPolicy(h.Settings.Get("registration.mode"), h.seedSystemArtifactsTx)
	user, isNewUser, err := h.DB.GetOrCreateUserByOAuthSeeded(r.Context(),
		provider, providerID, providerEmail, providerEmailVerified, username,
		isActive, !isActive, seeder,
		database.WithInitialLocale(initialLocale))
	if err != nil {
		if errors.Is(err, database.ErrEmailCollision) {
			// Account linking is not implemented yet; users with an existing
			// email address must sign in through their original method.
			h.socialError(w, r, frontendURL, "email_exists")
			return
		}
		slog.Error("get or create user by OAuth failed", "error", err)
		h.socialError(w, r, frontendURL, "internal_error")
		return
	}

	r = r.WithContext(dbaccount.As(r.Context(), user.ID))

	// Check is_active (C6).
	if !user.IsActive {
		// New users in approval-mode: reveal pending state — they know they just registered.
		// Existing inactive users: generic code to avoid leaking status via URL/logs.
		if isNewUser && user.PendingApproval {
			h.socialError(w, r, frontendURL, "account_pending_approval")
		} else {
			h.socialError(w, r, frontendURL, "account_inactive")
		}
		return
	}
	// Update last login timestamp.
	_ = h.DB.UpdateLoginSuccess(r.Context(), user.ID)

	slog.Info("auth.login_success", "user_id", user.ID, "method", "social", "provider", provider)
	h.logEvent(user.ID, "login_success", middleware.ClientIP(r), r.UserAgent(), map[string]string{"method": "social", "provider": provider})

	// Generate a short-lived auth code (30s, single-use) for the frontend.
	authCode, err := GenerateToken()
	if err != nil {
		slog.Error("generate auth code failed", "error", err)
		h.socialError(w, r, frontendURL, "internal_error")
		return
	}

	codeHash := HashToken(authCode)
	if err := h.DB.CreateAuthCode(r.Context(), uuid.MustParse(user.ID), user.SessionGeneration, codeHash, "", "",
		time.Now().Add(30*time.Second)); errors.Is(err, database.ErrAccountInactive) {
		h.socialError(w, r, frontendURL, "account_inactive")
		return
	} else if errors.Is(err, database.ErrSessionsEnded) {
		h.socialError(w, r, frontendURL, "session_expired")
		return
	} else if err != nil {
		slog.Error("create auth code failed", "error", err)
		h.socialError(w, r, frontendURL, "internal_error")
		return
	}

	// Redirect to frontend callback page with the auth code (URL-encoded for defense-in-depth).
	http.Redirect(w, r, frontendURL+"/callback?code="+url.QueryEscape(authCode), http.StatusTemporaryRedirect)
}

const socialLocaleCookieName = "oauth_locale"

// socialLocaleCookie describes the cookie that carries the pre-login
// interface language through the provider round trip.
func socialLocaleCookie(locale string) authCookie {
	return socialFlowCookie(socialLocaleCookieName, locale)
}

// oauthStateCookie describes the CSRF state cookie of the provider round
// trip.
func oauthStateCookie(state string) authCookie {
	return socialFlowCookie("oauth_state", state)
}

// oauthFlowCookieMaxAge bounds the cookies of one provider round trip.
const oauthFlowCookieMaxAge = 300 // 5 minutes

// socialFlowCookie describes a cookie read back on the provider callback.
// SameSite=Lax lets it travel with the provider's top-level redirect. These
// cookies go through setAppURLCookie, so Secure follows the effective app.url
// setting (which also yields the provider callback URL), as for the refresh
// cookie, and not the scheme of the request that started the flow.
func socialFlowCookie(name, value string) authCookie {
	return authCookie{
		name:     name,
		value:    value,
		path:     "/api/v1/auth/social",
		sameSite: http.SameSiteLaxMode,
		maxAge:   oauthFlowCookieMaxAge,
	}
}

// socialError redirects to the frontend login page with an error code.
func (h *Handler) socialError(w http.ResponseWriter, r *http.Request, frontendURL, errCode string) {
	http.Redirect(w, r, frontendURL+"/login?error="+errCode, http.StatusTemporaryRedirect)
}

// --- Provider Profile Fetching ---

func (h *Handler) fetchProviderProfile(ctx context.Context, provider string, token *oauth2.Token) (providerID, email string, emailVerified bool, username string, err error) {
	client := oauth2.NewClient(ctx, oauth2.StaticTokenSource(token))

	switch provider {
	case "strava":
		return h.fetchStravaProfile(client)
	case "google":
		return h.fetchGoogleProfile(client)
	default:
		return "", "", false, "", fmt.Errorf("unknown provider: %s", provider)
	}
}

func (h *Handler) fetchStravaProfile(client *http.Client) (string, string, bool, string, error) {
	resp, err := client.Get("https://www.strava.com/api/v3/athlete")
	if err != nil {
		return "", "", false, "", fmt.Errorf("strava athlete request: %w", err)
	}
	defer resp.Body.Close()

	// Check provider API status before parsing (I8).
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", "", false, "", fmt.Errorf("strava API returned %d: %s", resp.StatusCode, string(errBody))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MB max
	if err != nil {
		return "", "", false, "", fmt.Errorf("read strava response: %w", err)
	}

	// NOTE: Strava may return empty email (user privacy settings). Users created
	// without email cannot use password login or forgot-password. They are permanently
	// bound to Strava OAuth until they add an email via account settings (future feature).
	var athlete struct {
		ID        int64  `json:"id"`
		FirstName string `json:"firstname"`
		LastName  string `json:"lastname"`
		Email     string `json:"email"` // may be empty (privacy settings)
	}
	if err := json.Unmarshal(body, &athlete); err != nil {
		return "", "", false, "", fmt.Errorf("decode strava athlete: %w", err)
	}

	username := strings.TrimSpace(athlete.FirstName + " " + athlete.LastName)
	if username == "" {
		username = "strava_" + strconv.FormatInt(athlete.ID, 10)
	}

	return strconv.FormatInt(athlete.ID, 10), athlete.Email, false, username, nil
}

func (h *Handler) fetchGoogleProfile(client *http.Client) (string, string, bool, string, error) {
	resp, err := client.Get("https://www.googleapis.com/oauth2/v2/userinfo")
	if err != nil {
		return "", "", false, "", fmt.Errorf("google userinfo request: %w", err)
	}
	defer resp.Body.Close()

	// Check provider API status before parsing (I8).
	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", "", false, "", fmt.Errorf("google API returned %d: %s", resp.StatusCode, string(errBody))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MB max
	if err != nil {
		return "", "", false, "", fmt.Errorf("read google response: %w", err)
	}

	var profile struct {
		ID            string `json:"id"`
		Email         string `json:"email"`
		VerifiedEmail bool   `json:"verified_email"`
		Name          string `json:"name"`
	}
	if err := json.Unmarshal(body, &profile); err != nil {
		return "", "", false, "", fmt.Errorf("decode google profile: %w", err)
	}

	return profile.ID, profile.Email, profile.VerifiedEmail, profile.Name, nil
}
