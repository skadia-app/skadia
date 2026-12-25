// Package secretstore encrypts the credentials Skadia keeps in the database,
// such as passwords and API keys, and lists the places that hold them.
package secretstore

import (
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/skadia-app/skadia/services/api/internal/crypto"
)

var (
	// ErrNoKey is returned when no key is set to encrypt or decrypt with.
	ErrNoKey = errors.New("no encryption key is configured")
	// ErrUnreadable is returned for a value that no key can decrypt at its place:
	// it was encrypted with another key, belongs elsewhere or is damaged.
	ErrUnreadable = errors.New("stored value cannot be decrypted")
	// ErrMisplaced is the ErrUnreadable of a value whose key is known: it belongs
	// to another place or is damaged.
	ErrMisplaced = fmt.Errorf("%w at this place", ErrUnreadable)
)

// boundPrefix starts a value of the form "v2:<key ID>:<base64>". The older
// format is plain base64, which has no colon.
const boundPrefix = "v2:"

// What is derived from a configured key. The texts are part of the stored format.
const (
	purposeID      = "skadia.secrets.v2.id"
	purposeCipher  = "skadia.secrets.v2.aes-256-gcm"
	purposeDerived = "skadia.derived."
)

// Keys are the encryption keys of the configuration, each 64 hex characters.
type Keys struct {
	Current  string   // ENCRYPTION_KEY
	Previous []string // ENCRYPTION_KEY_PREVIOUS

	// The variables that were used before there was one key for everything.
	Settings string // SETTINGS_ENCRYPTION_KEY
	OAuth    string // OAUTH_ENCRYPTION_KEY
	LLM      string // LLM_ENCRYPTION_KEY
	Komoot   string // KOMOOT_ENCRYPTION_KEY
}

// KeysFrom reads the keys of the configuration. get returns the value of a
// variable, empty if it is not set.
func KeysFrom(get func(variable string) string) Keys {
	return Keys{
		Current: get("ENCRYPTION_KEY"),
		Previous: strings.FieldsFunc(get("ENCRYPTION_KEY_PREVIOUS"), func(r rune) bool {
			return r == ',' || unicode.IsSpace(r)
		}),
		Settings: get("SETTINGS_ENCRYPTION_KEY"),
		OAuth:    get("OAUTH_ENCRYPTION_KEY"),
		LLM:      get("LLM_ENCRYPTION_KEY"),
		Komoot:   get("KOMOOT_ENCRYPTION_KEY"),
	}
}

// Ring encrypts with one key and decrypts with every configured one. A nil Ring
// has no keys.
type Ring struct {
	// current is nil when only previous keys are set: values can be read then,
	// but not stored.
	current *key
	read    []*key
}

// Variable names a key of the configuration.
type Variable struct {
	Name string `json:"name"`
	// Position is the place of the key in ENCRYPTION_KEY_PREVIOUS, counted from 1.
	Position int `json:"position,omitempty"`
}

type key struct {
	// variables are all that hold this key.
	variables []Variable

	hex    string
	secret []byte
	id     string
	aead   cipher.AEAD
}

// NewRing checks the keys. It returns nil if there are none. No error contains a
// key.
func NewRing(keys Keys) (*Ring, error) {
	ring := &Ring{}
	add := func(value string, variable Variable) (*key, error) {
		if value == "" {
			return nil, nil
		}
		parsed, err := newKey(value)
		if err != nil {
			return nil, fmt.Errorf("%s %w", variable.Name, err)
		}
		if i := slices.IndexFunc(ring.read, func(k *key) bool { return k.id == parsed.id }); i >= 0 {
			ring.read[i].variables = append(ring.read[i].variables, variable)
			return ring.read[i], nil
		}
		parsed.variables = []Variable{variable}
		ring.read = append(ring.read, parsed)
		return parsed, nil
	}

	var err error
	if ring.current, err = add(keys.Current, Variable{Name: "ENCRYPTION_KEY"}); err != nil {
		return nil, err
	}
	for i, value := range keys.Previous {
		if _, err := add(value, Variable{Name: "ENCRYPTION_KEY_PREVIOUS", Position: i + 1}); err != nil {
			return nil, err
		}
	}
	for _, variable := range []struct{ name, value string }{
		// The first one that is set takes the place of ENCRYPTION_KEY.
		{"SETTINGS_ENCRYPTION_KEY", keys.Settings},
		{"OAUTH_ENCRYPTION_KEY", keys.OAuth},
		{"LLM_ENCRYPTION_KEY", keys.LLM},
		{"KOMOOT_ENCRYPTION_KEY", keys.Komoot},
	} {
		older, err := add(variable.value, Variable{Name: variable.name})
		if err != nil {
			return nil, err
		}
		ring.current = cmp.Or(ring.current, older)
	}
	if len(ring.read) == 0 {
		return nil, nil
	}
	return ring, nil
}

func newKey(value string) (*key, error) {
	secret, err := hex.DecodeString(value)
	if err != nil || len(secret) != 32 {
		return nil, errors.New("must be 64 hex chars (32 bytes). Generate: openssl rand -hex 32")
	}
	id, err := derive(secret, purposeID, 8)
	if err != nil {
		return nil, err
	}
	cipherKey, err := derive(secret, purposeCipher, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cipherKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &key{hex: value, secret: secret, id: hex.EncodeToString(id), aead: aead}, nil
}

func derive(secret []byte, purpose string, length int) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, purpose, length)
}

// CanSeal reports whether values can be stored.
func (r *Ring) CanSeal() bool { return r != nil && r.current != nil }

// CanOpen reports whether there is a key to read values with.
func (r *Ring) CanOpen() bool { return r != nil && len(r.read) > 0 }

// Seal encrypts a value for its place.
func (r *Ring) Seal(place Binding, plaintext string) (string, error) {
	if place.store() == "" {
		return "", errors.New("an encrypted value needs a place")
	}
	if !r.CanSeal() {
		return "", ErrNoKey
	}
	nonce := make([]byte, r.current.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := r.current.aead.Seal(nonce, nonce, []byte(plaintext), place.additionalData())
	return r.CurrentPrefix() + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts the value stored at the place.
func (r *Ring) Open(place Binding, stored string) (string, error) {
	plaintext, _, err := r.open(place, stored)
	return plaintext, err
}

// KeyOf returns the key that decrypts the value stored at the place, as its index
// in Keys.
func (r *Ring) KeyOf(place Binding, stored string) (int, error) {
	_, found, err := r.open(place, stored)
	return found, err
}

// ConfiguredKey describes a key without giving it away.
type ConfiguredKey struct {
	Variables []Variable
	// Current is the key that values are stored with.
	Current bool
}

// Keys lists the configured keys.
func (r *Ring) Keys() []ConfiguredKey {
	if r == nil {
		return nil
	}
	keys := make([]ConfiguredKey, len(r.read))
	for i, k := range r.read {
		keys[i] = ConfiguredKey{Variables: slices.Clone(k.variables), Current: k == r.current}
	}
	return keys
}

// CurrentPrefix is what the values start with that Seal returns, empty when
// nothing can be stored.
func (r *Ring) CurrentPrefix() string {
	if !r.CanSeal() {
		return ""
	}
	return boundPrefix + r.current.id + ":"
}

// open returns the value with the index of its key.
func (r *Ring) open(place Binding, stored string) (string, int, error) {
	if place.store() == "" {
		return "", 0, errors.New("an encrypted value needs a place")
	}
	if !r.CanOpen() {
		return "", 0, ErrNoKey
	}
	if bound, ok := strings.CutPrefix(stored, boundPrefix); ok {
		return r.openBound(place, bound)
	}
	// The older format names neither key nor place.
	for i, k := range r.read {
		if plaintext, err := crypto.Decrypt(stored, k.hex); err == nil {
			return plaintext, i, nil
		}
	}
	return "", 0, ErrUnreadable
}

func (r *Ring) openBound(place Binding, bound string) (string, int, error) {
	id, encoded, _ := strings.Cut(bound, ":")
	i := slices.IndexFunc(r.read, func(k *key) bool { return k.id == id })
	if i < 0 {
		return "", 0, ErrUnreadable
	}
	aead := r.read[i].aead
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sealed) < aead.NonceSize() {
		return "", 0, ErrMisplaced
	}
	nonce, ciphertext := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, place.additionalData())
	if err != nil {
		return "", 0, ErrMisplaced
	}
	return string(plaintext), i, nil
}

// Derive returns 32 bytes for another purpose than encrypting stored values.
// They change with the key.
func (r *Ring) Derive(purpose string) ([]byte, error) {
	if !r.CanOpen() {
		return nil, ErrNoKey
	}
	k := r.current
	if k == nil {
		k = r.read[0]
	}
	return derive(k.secret, purposeDerived+purpose, 32)
}
