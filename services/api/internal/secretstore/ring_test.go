package secretstore

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/crypto"
)

const (
	user      = "11111111-2222-4333-8444-555555555555"
	otherUser = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	mail      = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
)

func hexKey(pair string) string { return strings.Repeat(pair, 32) }

func ringOf(t *testing.T, keys Keys) *Ring {
	t.Helper()
	ring, err := NewRing(keys)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func seal(t *testing.T, ring *Ring, place Binding, value string) string {
	t.Helper()
	sealed, err := ring.Seal(place, value)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// sealOlder encrypts as Skadia did before values were bound to their place.
func sealOlder(t *testing.T, key, value string) string {
	t.Helper()
	sealed, err := crypto.Encrypt(value, key)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// places are values as they are stored in the bound format with the key 01…01.
// They must stay readable: a change of the format needs a new prefix.
var places = []struct {
	name   string
	place  Binding
	stored string
}{
	{"setting", Setting("smtp.password"), "v2:f4ad1fad3fe44e84:R2NsWv8GOiWE+Sj8j8Oo4wGBpZiwOYqD6YZBWmiWspn6D7mj72VZXDnPLEA="},
	{"map layer", InstanceMapLayer([]string{"https://a.example.org:443", "https://b.example.org:443"}), "v2:f4ad1fad3fe44e84:AZjhxb7DS14HiC5hjanRMIKaHhOlaSwzFYRRl5qKR+sxszDkGygby4UBDDgyUA=="},
	{"map layer of a user", UserMapLayer(user, []string{"https://a.example.org:443"}), "v2:f4ad1fad3fe44e84:rQyKm8pnxNFJvhH5om2v0wpJf7rLRjtO1wA/R2K7YcRD5unSqW7YVSIudUQUQD2/o53+sLY8iC0="},
	{"model role", ModelRole("tool_agent", "openai", "https://llm.example.org/v1"), "v2:f4ad1fad3fe44e84:PiRPv7ZP+G0Xsv5cnRAbJDUE6PUi/Ctrw/ZWMVPrVH5qVA4CU5kmETdOTlF6RvE="},
	{"Komoot password", KomootPassword(user), "v2:f4ad1fad3fe44e84:1RPoPxNQgkMWTcdRRGIASINYCt6DfjpqOOyOmzpqOdj7uFqgrYj/5gSRoY4nL/c9RCgIGQ=="},
	{"mail recipient", MailRecipient(mail), "v2:f4ad1fad3fe44e84:aTTUQgwyeNueBsyB3F7+ahqLl6Yv7msVzkD9EFv97Ye0qnyrWlBM3H/8ibJ7YQ47mAiA"},
	{"mail content", MailPayload(mail), "v2:f4ad1fad3fe44e84:mnBzR2wDXxfb7ej/v82MkO7J6Ybk1wSwhgZYoDIjWT3L6hkifGpD7qz5O47sURoxcw=="},
}

func TestRing_ReadsStoredValues(t *testing.T) {
	ring := ringOf(t, Keys{Current: hexKey("01")})
	for _, tc := range places {
		if got, err := ring.Open(tc.place, tc.stored); err != nil || got != "value of "+tc.name {
			t.Errorf("%s: got %q, %v", tc.name, got, err)
		}
	}
}

// A bound value can be read at its own place only.
func TestRing_Binding(t *testing.T) {
	bound := ringOf(t, Keys{Current: hexKey("01")})
	all := []Binding{
		Setting("google.client_secret"),
		InstanceMapLayer(nil),
		InstanceMapLayer([]string{"https://a.example.org:443"}),
		InstanceMapLayer([]string{"https://b.example.org:443", "https://a.example.org:443"}),
		InstanceMapLayer([]string{"https://a.example.org:443https://b.example.org:443"}),
		UserMapLayer(otherUser, []string{"https://a.example.org:443"}),
		ModelRole("vision", "openai", "https://llm.example.org/v1"),
		ModelRole("tool_agent", "ollama", "https://llm.example.org/v1"),
		ModelRole("tool_agent", "openai", "https://llm.example.org/v2"),
		ModelRole("openai", "tool_agent", "https://llm.example.org/v1"),
		KomootPassword(otherUser),
		MailRecipient(user),
		MailPayload(user),
	}
	for _, tc := range places {
		all = append(all, tc.place)
	}
	for i, from := range all {
		sealed := seal(t, bound, from, "secret")
		if !strings.HasPrefix(sealed, "v2:"+bound.current.id+":") {
			t.Fatalf("%v: stored as %q", from, sealed)
		}
		for j, at := range all {
			got, err := bound.Open(at, sealed)
			if i == j && (err != nil || got != "secret") {
				t.Errorf("%v: got %q, %v", from, got, err)
			}
			if i != j && (!errors.Is(err, ErrUnreadable) || got != "") {
				t.Errorf("%v read at %v: %q, %v", from, at, got, err)
			}
		}
	}
	if _, err := bound.Open(KomootPassword(otherUser), seal(t, bound, KomootPassword(strings.ToUpper(otherUser)), "secret")); err != nil {
		t.Errorf("another form of the same ID: %v", err)
	}
	if _, err := bound.Seal(Binding{}, "secret"); err == nil {
		t.Error("sealed without a place")
	}
	if _, err := bound.Open(Binding{}, "secret"); err == nil {
		t.Error("opened without a place")
	}
}

func TestRing_Unreadable(t *testing.T) {
	ring := ringOf(t, Keys{Current: hexKey("01")})
	place := Setting("smtp.password")
	bound := seal(t, ring, place, "secret")
	older := sealOlder(t, hexKey("01"), "secret")
	id := ring.current.id
	for name, stored := range map[string]string{
		"empty": "", "text": "secret", "only the prefix": "v2:", "no value": "v2:" + id, "empty value": "v2:" + id + ":",
		"not base64": "v2:" + id + ":%", "too short": "v2:" + id + ":AAAA", "unknown key": "v2:0000000000000000:" + bound[len("v2:"+id+":"):],
		"cut off": bound[:len(bound)-4], "older format cut off": older[:len(older)-4], "unknown format": "v3" + bound[2:],
		"other key":        seal(t, ringOf(t, Keys{Current: hexKey("02")}), place, "secret"),
		"older, other key": sealOlder(t, hexKey("02"), "secret"),
	} {
		if got, err := ring.Open(place, stored); !errors.Is(err, ErrUnreadable) || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

// Every installation had some of the four older variables. It must read all its
// values after the update, whether or not it gets ENCRYPTION_KEY, and store all
// of them with one key.
func TestRing_OlderVariables(t *testing.T) {
	for set := range 1 << 5 {
		choose := func(bit int, pair string) string {
			if set&(1<<bit) == 0 {
				return ""
			}
			return hexKey(pair)
		}
		keys := Keys{Settings: choose(0, "0a"), OAuth: choose(1, "0b"), LLM: choose(2, "0c"), Komoot: choose(3, "0d"), Current: choose(4, "0e")}
		ring := ringOf(t, keys)
		if ring.CanSeal() != (set != 0) || ring.CanOpen() != (set != 0) {
			t.Fatalf("%05b: can seal %t, can open %t", set, ring.CanSeal(), ring.CanOpen())
		}
		if set == 0 {
			continue
		}
		only := ringOf(t, Keys{Current: cmp.Or(keys.Current, keys.Settings, keys.OAuth, keys.LLM, keys.Komoot)})
		for _, tc := range places {
			stored := seal(t, ring, tc.place, "new")
			for name, reader := range map[string]*Ring{"all keys": ring, "the expected key": only} {
				if got, err := reader.Open(tc.place, stored); err != nil || got != "new" {
					t.Errorf("%05b %s: with %s, the value is %q, %v", set, tc.name, name, got, err)
				}
			}
			for _, before := range []string{keys.Settings, keys.OAuth, keys.LLM, keys.Komoot} {
				if before == "" {
					continue
				}
				if got, err := ring.Open(tc.place, sealOlder(t, before, "old")); err != nil || got != "old" {
					t.Errorf("%05b %s: value from before %q, %v", set, tc.name, got, err)
				}
			}
		}
	}
}

// Before there was a version byte, a value started with its nonce, which can
// look like that byte.
func TestRing_ValueWithoutVersion(t *testing.T) {
	ring := ringOf(t, Keys{Current: hexKey("01")})
	place := Setting("smtp.password")
	var versioned []byte
	for len(versioned) < 2 || versioned[1] != versioned[0] {
		var err error
		if versioned, err = base64.StdEncoding.DecodeString(sealOlder(t, hexKey("01"), "secret")); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ring.Open(place, base64.StdEncoding.EncodeToString(versioned[1:])); err != nil || got != "secret" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestRing_PreviousKeys(t *testing.T) {
	place := KomootPassword(user)
	first, second := ringOf(t, Keys{Current: hexKey("01")}), ringOf(t, Keys{Current: hexKey("02")})
	stored := []string{
		sealOlder(t, hexKey("01"), "secret"), seal(t, first, place, "secret"),
		sealOlder(t, hexKey("02"), "secret"), seal(t, second, place, "secret"),
	}
	for name, ring := range map[string]*Ring{
		"with a new key":   ringOf(t, Keys{Current: hexKey("03"), Previous: []string{hexKey("02"), hexKey("01")}}),
		"without one":      ringOf(t, Keys{Previous: []string{hexKey("01"), hexKey("02")}}),
		"named repeatedly": ringOf(t, Keys{Current: hexKey("01"), Previous: []string{hexKey("01"), hexKey("02"), hexKey("02")}, LLM: hexKey("01")}),
	} {
		for i, value := range stored {
			if got, err := ring.Open(place, value); err != nil || got != "secret" {
				t.Errorf("%s: value %d is %q, %v", name, i, got, err)
			}
		}
	}

	older := ringOf(t, Keys{Previous: []string{hexKey("01")}, Settings: hexKey("02")})
	if got, err := second.Open(place, seal(t, older, place, "secret")); err != nil || got != "secret" {
		t.Errorf("with a previous key and an older variable, not stored with the variable: %q, %v", got, err)
	}

	readOnly := ringOf(t, Keys{Previous: []string{hexKey("01")}})
	if _, err := readOnly.Seal(place, "secret"); !errors.Is(err, ErrNoKey) || readOnly.CanSeal() {
		t.Errorf("stored with a previous key: %v", err)
	}
}

func TestRing_WithoutKeys(t *testing.T) {
	ring := ringOf(t, Keys{})
	if ring != nil || ring.CanSeal() || ring.CanOpen() {
		t.Fatalf("got %v", ring)
	}
	place := KomootPassword(user)
	_, sealErr := ring.Seal(place, "secret")
	_, openErr := ring.Open(place, "secret")
	_, deriveErr := ring.Derive("test")
	for _, err := range []error{sealErr, openErr, deriveErr} {
		if !errors.Is(err, ErrNoKey) {
			t.Errorf("got %v", err)
		}
	}
}

func TestNewRing_InvalidKey(t *testing.T) {
	for _, value := range []string{"short", hexKey("0g"), hexKey("01") + "02", " " + hexKey("01")} {
		for variable, keys := range map[string]Keys{
			"ENCRYPTION_KEY": {Current: value}, "ENCRYPTION_KEY_PREVIOUS": {Current: hexKey("01"), Previous: []string{value}},
			"SETTINGS_ENCRYPTION_KEY": {Settings: value}, "OAUTH_ENCRYPTION_KEY": {OAuth: value},
			"LLM_ENCRYPTION_KEY": {LLM: value}, "KOMOOT_ENCRYPTION_KEY": {Komoot: value},
		} {
			ring, err := NewRing(keys)
			if err == nil || ring != nil || !strings.HasPrefix(err.Error(), variable+" ") || strings.Contains(err.Error(), value) {
				t.Errorf("%s: got %v, %v", variable, ring, err)
			}
		}
	}
}

func TestRing_Derive(t *testing.T) {
	derived := func(keys Keys, purpose string) []byte {
		secret, err := ringOf(t, keys).Derive(purpose)
		if err != nil || len(secret) != 32 {
			t.Fatalf("got %d bytes, %v", len(secret), err)
		}
		return secret
	}
	ref := derived(Keys{Current: hexKey("ab")}, "one")
	if !bytes.Equal(ref, derived(Keys{Current: hexKey("AB"), Previous: []string{hexKey("01")}}, "one")) {
		t.Error("differs for the same key")
	}
	if !bytes.Equal(ref, derived(Keys{Previous: []string{hexKey("ab"), hexKey("01")}}, "one")) {
		t.Error("differs when the key is only a previous one")
	}
	all := [][]byte{ref, derived(Keys{Current: hexKey("ab")}, "two"), derived(Keys{Current: hexKey("cd")}, "one"), bytes.Repeat([]byte{0xab}, 32)}
	for i, secret := range all {
		if slices.IndexFunc(all, func(other []byte) bool { return bytes.Equal(secret, other) }) != i {
			t.Errorf("secret %d is not independent", i)
		}
	}
}

func TestRing_KeyOf(t *testing.T) {
	ring := ringOf(t, Keys{Current: hexKey("01"), Previous: []string{hexKey("02"), hexKey("AB")}, LLM: hexKey("ab"), Komoot: hexKey("01")})
	want := []ConfiguredKey{
		{Variables: []Variable{{Name: "ENCRYPTION_KEY"}, {Name: "KOMOOT_ENCRYPTION_KEY"}}, Current: true},
		{Variables: []Variable{{Name: "ENCRYPTION_KEY_PREVIOUS", Position: 1}}},
		{Variables: []Variable{{Name: "ENCRYPTION_KEY_PREVIOUS", Position: 2}, {Name: "LLM_ENCRYPTION_KEY"}}},
	}
	if got := ring.Keys(); !slices.EqualFunc(got, want, func(a, b ConfiguredKey) bool {
		return a.Current == b.Current && slices.Equal(a.Variables, b.Variables)
	}) {
		t.Errorf("keys %+v, want %+v", got, want)
	}
	place := KomootPassword(user)
	for i, pair := range []string{"01", "02", "ab"} {
		bound := seal(t, ringOf(t, Keys{Current: hexKey(pair)}), place, "secret")
		for _, stored := range []string{bound, sealOlder(t, hexKey(pair), "secret")} {
			if got, err := ring.KeyOf(place, stored); err != nil || got != i {
				t.Errorf("key %s: got %d, %v", pair, got, err)
			}
		}
		if strings.HasPrefix(bound, ring.CurrentPrefix()) != (i == 0) {
			t.Errorf("key %s: stored as %q, the current prefix is %q", pair, bound, ring.CurrentPrefix())
		}
		if _, err := ring.KeyOf(KomootPassword(otherUser), bound); !errors.Is(err, ErrMisplaced) || !errors.Is(err, ErrUnreadable) {
			t.Errorf("key %s at another place: %v", pair, err)
		}
	}
	for _, stored := range []string{seal(t, ringOf(t, Keys{Current: hexKey("03")}), place, "secret"), sealOlder(t, hexKey("03"), "secret")} {
		if _, err := ring.KeyOf(place, stored); !errors.Is(err, ErrUnreadable) || errors.Is(err, ErrMisplaced) {
			t.Errorf("unknown key: %v", err)
		}
	}
	if none := ringOf(t, Keys{}); none.Keys() != nil || none.CurrentPrefix() != "" || ringOf(t, Keys{Previous: []string{hexKey("01")}}).CurrentPrefix() != "" {
		t.Error("a ring that stores nothing has a prefix")
	}
}
