package secretstore

import (
	"encoding/binary"

	"github.com/google/uuid"
)

// Names of the places that keep encrypted values.
const (
	storeSettings      = "server_settings"
	storeMapLayers     = "map_layers"
	storeUserMapLayers = "user_map_layers"
	storeModels        = "llm_system_config"
	storeKomoot        = "komoot_credentials"
	storeGarmin        = "garmin_connections"
	storeMails         = "email_outbox"
)

// Binding is the place an encrypted value belongs to. A value that is copied to
// another place cannot be decrypted there.
//
// What a binding is made of is part of the stored format: a value becomes
// unreadable when one of its fields changes. That includes the form in which a
// caller writes an address or a name, and it means that a migration must not
// copy or rename such rows. Only this package makes bindings, so all places
// with encrypted values are listed here. Package reencrypt has their columns.
type Binding struct{ fields []string }

// Setting is the place of a server setting.
func Setting(key string) Binding {
	return Binding{[]string{storeSettings, key}}
}

// InstanceMapLayer is the place of the key of a map layer of the installation,
// entered for the servers.
func InstanceMapLayer(servers []string) Binding {
	return Binding{append([]string{storeMapLayers}, servers...)}
}

// UserMapLayer is the place of the key of a map layer of a user, entered for the
// servers.
func UserMapLayer(userID string, servers []string) Binding {
	return Binding{append([]string{storeUserMapLayers, canonicalID(userID)}, servers...)}
}

// ModelRole is the place of the API key of a model role. The address must be in
// the canonical form, see model.LLMKeyBinding.
func ModelRole(role, backendType, address string) Binding {
	return Binding{[]string{storeModels, role, backendType, address}}
}

// KomootPassword is the place of the Komoot password of a user.
func KomootPassword(userID string) Binding {
	return Binding{[]string{storeKomoot, canonicalID(userID)}}
}

// GarminKey is the place of the key to the Garmin account of a user.
func GarminKey(userID string) Binding {
	return Binding{[]string{storeGarmin, canonicalID(userID)}}
}

// MailRecipient is the place of the recipient of a queued mail.
func MailRecipient(id string) Binding {
	return Binding{[]string{storeMails, "recipient_ciphertext", canonicalID(id)}}
}

// MailPayload is the place of the content of a queued mail.
func MailPayload(id string) Binding {
	return Binding{[]string{storeMails, "payload_ciphertext", canonicalID(id)}}
}

// canonicalID writes an ID as the database does.
func canonicalID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

func (b Binding) store() string {
	if len(b.fields) == 0 {
		return ""
	}
	return b.fields[0]
}

// additionalData encodes the fields with their lengths, so that no two bindings
// have the same encoding.
func (b Binding) additionalData() []byte {
	var out []byte
	for _, field := range b.fields {
		out = binary.BigEndian.AppendUint32(out, uint32(len(field)))
		out = append(out, field...)
	}
	return out
}
