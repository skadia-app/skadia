package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

const (
	mapLayerSecretField = "auth_secret"
	// secretPlaceholder is where an address takes the key of the layer.
	secretPlaceholder = "{secret}"

	mapLayerSecretMaxLen     = 1024
	mapLayerAuthHeaderMaxLen = 64

	// MapLayerSecretMissing is the code for a layer that needs a key and has none.
	MapLayerSecretMissing = "secret_missing"
)

// MapLayerSecretColumns are the database columns of MapLayerSecret.
var MapLayerSecretColumns = []string{"auth_secret_enc", "auth_secret_origins"}

// MapLayerSecret is the key a map server asks for, as it is stored. The Skadia
// server sends it in the address or in the header AuthHeader. In JSON it is only
// true or false: whether there is one.
type MapLayerSecret struct {
	Encrypted *string
	// Origins are the servers the key was entered for. It is sent to no other.
	Origins []string
}

// MarshalJSON tells whether there is a key.
func (s MapLayerSecret) MarshalJSON() ([]byte, error) { return json.Marshal(s.IsSet()) }

// UnmarshalJSON sets nothing: a key is entered with SealMapLayerSecret only.
func (s *MapLayerSecret) UnmarshalJSON([]byte) error { return nil }

// Open decrypts the key of a layer in the scope, for OwnMapLayer of the user.
func (s MapLayerSecret) Open(secrets *secretstore.Ring, scope MapLayerScope, userID string) (string, error) {
	if s.Encrypted == nil {
		return "", errors.New("the layer has no key")
	}
	return secrets.Open(mapLayerSecretPlace(scope, userID, s.Origins), *s.Encrypted)
}

// A key is bound to the servers it was entered for and to its user, but not to
// the layer: another layer of the same user would send it to the same servers.
func mapLayerSecretPlace(scope MapLayerScope, userID string, origins []string) secretstore.Binding {
	if scope == OwnMapLayer {
		return secretstore.UserMapLayer(userID, origins)
	}
	return secretstore.InstanceMapLayer(origins)
}

// IsSet reports whether there is a key.
func (s MapLayerSecret) IsSet() bool { return s.Encrypted != nil }

// MaySendTo reports whether the key was entered for the server.
func (s MapLayerSecret) MaySendTo(server TileServer) bool {
	return slices.Contains(s.Origins, server.String())
}

// UsesSecret reports whether the server of the layer asks for a key.
func (f *MapLayerFields) UsesSecret() bool { return f.AuthHeader != nil || f.secretInAddress() }

func (f *MapLayerFields) secretInAddress() bool {
	if f.URLTemplate == nil {
		return false
	}
	// What follows is not sent.
	sent, _, _ := strings.Cut(*f.URLTemplate, "#")
	return strings.Contains(sent, secretPlaceholder)
}

// enteredMapLayerSecret stands for a new key among the values of a layer. It
// encrypts the key once the servers are known that it is bound to.
type enteredMapLayerSecret func(origins []string) (string, error)

// validMapLayerSecret refuses spaces around the key too: they come from copying,
// and a header would lose them.
func validMapLayerSecret(secret string) bool {
	return secret != "" && len(secret) <= mapLayerSecretMaxLen && strings.Trim(secret, " ") == secret &&
		!strings.ContainsFunc(secret, func(r rune) bool { return r < ' ' || r > '~' })
}

// SealMapLayerSecret replaces the key in values, a decoded JSON object, by a
// function that encrypts it for a layer in the scope, for OwnMapLayer of the
// user. NewMapLayerFields and PrepareMapLayerPatch take no other, so the code
// that checks, compares and stores layers never has the key itself.
func SealMapLayerSecret(values map[string]any, secrets *secretstore.Ring, scope MapLayerScope, userID string) error {
	value := values[mapLayerSecretField]
	if value == nil {
		return nil
	}
	secret, ok := value.(string)
	if !ok || !validMapLayerSecret(secret) {
		return errInvalidMapLayerSecret()
	}
	if !secrets.CanSeal() {
		return &MapLayerFieldError{mapLayerSecretField, "encryption_not_configured",
			errors.New("this installation has no key to encrypt secrets with")}
	}
	values[mapLayerSecretField] = enteredMapLayerSecret(func(origins []string) (string, error) {
		return secrets.Seal(mapLayerSecretPlace(scope, userID, origins), secret)
	})
	return nil
}

// DropMapLayerSecret removes the key from a row of an export, where it does not
// belong.
func DropMapLayerSecret(row map[string]any) {
	delete(row, mapLayerSecretField)
	for _, column := range MapLayerSecretColumns {
		delete(row, column)
	}
}

func errInvalidMapLayerSecret() error {
	return &MapLayerFieldError{mapLayerSecretField, "invalid_secret",
		fmt.Errorf("auth_secret must have 1 to %d characters, only letters, digits, signs and inner spaces of ASCII", mapLayerSecretMaxLen)}
}

// applySecret sets or removes the key after the other fields were set. A key
// is bound to the servers of the address it comes with. The layer loses the
// header and the key when the browser loads it from now on, and the key when
// nothing uses it any more. Those sent in the same update stay for checkRules to
// refuse.
func (f *MapLayerFields) applySecret(values map[string]any) error {
	value, present := values[mapLayerSecretField]
	seal, entered := value.(enteredMapLayerSecret)
	switch {
	case entered:
		origins := f.origins()
		encrypted, err := seal(origins)
		if err != nil {
			return fmt.Errorf("encrypt the key of the layer: %w", err)
		}
		f.Secret = MapLayerSecret{Encrypted: &encrypted, Origins: origins}
	case value != nil:
		return errInvalidMapLayerSecret()
	case present:
		f.Secret = MapLayerSecret{}
	}
	if !f.ProxyThroughBackend && values["auth_header"] == nil {
		f.AuthHeader = nil
	}
	if !entered && (!f.ProxyThroughBackend || !f.UsesSecret()) {
		f.Secret = MapLayerSecret{}
	}
	return nil
}

// origins returns the servers of the address, none for one that cannot be used.
func (f *MapLayerFields) origins() []string {
	if f.URLTemplate == nil {
		return nil
	}
	servers, _ := tileTemplateServers(*f.URLTemplate, true)
	origins := make([]string, len(servers))
	for i, server := range servers {
		origins[i] = server.String()
	}
	return origins
}

var mapLayerSecretRules = []mapLayerRule{
	{[]string{"url_template", "proxy_through_backend", "auth_header", mapLayerSecretField}, func(f *MapLayerFields, _ MapLayerScope) error {
		if f.ProxyThroughBackend || !f.UsesSecret() && !f.Secret.IsSet() {
			return nil
		}
		return &MapLayerFieldError{"proxy_through_backend", "secret_requires_proxy",
			errors.New("only the Skadia server can send a key: {secret}, auth_header and auth_secret need proxy_through_backend")}
	}},
	{[]string{"url_template", "auth_header"}, func(f *MapLayerFields, _ MapLayerScope) error {
		if f.AuthHeader == nil || !f.secretInAddress() {
			return nil
		}
		return &MapLayerFieldError{"auth_header", "auth_ambiguous",
			errors.New("the key can be sent in the address ({secret}) or in auth_header, not in both")}
	}},
	{[]string{mapLayerSecretField}, func(f *MapLayerFields, _ MapLayerScope) error {
		if !f.Secret.IsSet() || f.UsesSecret() {
			return nil
		}
		return &MapLayerFieldError{mapLayerSecretField, "secret_not_used",
			errors.New("auth_secret needs {secret} in the address or auth_header")}
	}},
	{[]string{"enabled", "url_template", "proxy_through_backend", "auth_header", mapLayerSecretField}, func(f *MapLayerFields, _ MapLayerScope) error {
		if !f.Enabled || f.Secret.IsSet() || !f.UsesSecret() {
			return nil
		}
		return &MapLayerFieldError{mapLayerSecretField, MapLayerSecretMissing,
			errors.New("an enabled layer with {secret} or auth_header needs auth_secret")}
	}},
	{[]string{"url_template", mapLayerSecretField}, func(f *MapLayerFields, _ MapLayerScope) error {
		if !f.Secret.IsSet() || !slices.ContainsFunc(f.origins(), func(origin string) bool { return !slices.Contains(f.Secret.Origins, origin) }) {
			return nil
		}
		return &MapLayerFieldError{mapLayerSecretField, "secret_required_for_new_host",
			errors.New("the stored key was entered for another server: send auth_secret together with the new address")}
	}},
}

// The header name is a token of RFC 9110.
var reHeaderName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// reservedHeaders are the ones that control the connection or the form of the
// answer, that Skadia sets itself, that tell who asks or that change what is
// asked for. Servers may have more names for the last two.
var reservedHeaders = regexp.MustCompile(`(?i)^(?:(?:proxy|sec|if|content|access-control)-.*|proxy|` +
	`(?:x-)?remote-.*|x-(?:forwarded|auth-request|authenticated|webauth|ssl|original|rewrite|http-method)(?:-.*)?|` +
	`(?:.*-)?(?:client|connecting|real)-ip|x-method-override|` +
	`accept|accept-(?:charset|encoding|ranges)|connection|cookie2?|date|expect|forwarded|host|http2-settings|keep-alive|` +
	`max-forwards|origin|range|referer|set-cookie|te|trailer|transfer-encoding|upgrade|user-agent|via)$`)

func validAuthHeader(name *string) bool {
	// Some servers take an underscore for a hyphen.
	return name == nil || len(*name) <= mapLayerAuthHeaderMaxLen && reHeaderName.MatchString(*name) &&
		!reservedHeaders.MatchString(strings.ReplaceAll(*name, "_", "-"))
}

// escapeSecret writes the key so that it is a part of a path or the value of a
// parameter, whatever characters it has.
func escapeSecret(secret string) string {
	var escaped strings.Builder
	for i := range len(secret) {
		c := secret[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			escaped.WriteByte(c)
		} else {
			fmt.Fprintf(&escaped, "%%%02X", c)
		}
	}
	return escaped.String()
}
