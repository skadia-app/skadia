// Package reencrypt knows every database column with encrypted credentials. It
// stores their values again with the current key and tells which keys are in use.
package reencrypt

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// column is a database column with encrypted values. A new one must be added to
// columns, or its values are lost when the key they were stored with is removed.
type column struct {
	table, name string
	// id is the primary key of the table.
	id string
	// where limits the rows to those with encrypted values, all if empty.
	where string
	// place is what the binding needs besides the ID, as an array of text.
	place   string
	binding func(id string, place []*string) (secretstore.Binding, error)
}

var columns = []column{
	{table: "server_settings", name: "value", id: "key", where: "encrypted", binding: byID(secretstore.Setting)},
	{table: "map_layers", name: "auth_secret_enc", id: "id", place: "auth_secret_origins",
		binding: func(_ string, servers []*string) (secretstore.Binding, error) {
			return secretstore.InstanceMapLayer(texts(servers)), nil
		}},
	{table: "user_map_layers", name: "auth_secret_enc", id: "id", place: "user_id::text || auth_secret_origins",
		binding: func(_ string, place []*string) (secretstore.Binding, error) {
			user := texts(place)
			return secretstore.UserMapLayer(user[0], user[1:]), nil
		}},
	{table: "llm_system_config", name: "api_key_enc", id: "role", place: "ARRAY[backend_type, api_base]",
		binding: func(role string, place []*string) (secretstore.Binding, error) {
			binding, err := model.LLMKeyBinding(role, texts(place)[0], place[1])
			if err != nil {
				return binding, errAddressMissing
			}
			return binding, nil
		}},
	{table: "komoot_credentials", name: "encrypted_password", id: "user_id", binding: byID(secretstore.KomootPassword)},
	{table: "garmin_connections", name: "api_key_enc", id: "user_id", binding: byID(secretstore.GarminKey)},
	{table: "email_outbox", name: "recipient_ciphertext", id: "id", binding: byID(secretstore.MailRecipient)},
	{table: "email_outbox", name: "payload_ciphertext", id: "id", binding: byID(secretstore.MailPayload)},
}

func byID(binding func(string) secretstore.Binding) func(string, []*string) (secretstore.Binding, error) {
	return func(id string, _ []*string) (secretstore.Binding, error) { return binding(id), nil }
}

// texts replaces NULL by an empty text.
func texts(place []*string) []string {
	out := make([]string, len(place))
	for i, text := range place {
		if text != nil {
			out[i] = *text
		}
	}
	return out
}

// value is an encrypted value of a column.
type value struct {
	id, stored string
	place      []*string
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// values returns the values of the column that do not start with the prefix, all
// if it is empty. An empty value is none: the row of a mail that was sent stays
// without its content.
func (c column) values(ctx context.Context, db querier, prefix string) ([]value, error) {
	place, where := c.place, c.where
	if place == "" {
		place = "NULL::text[]"
	}
	if where == "" {
		where = "true"
	}
	rows, err := db.Query(ctx, fmt.Sprintf(
		`SELECT %[1]s::text, %[2]s, %[3]s FROM %[4]s
		 WHERE %[3]s <> '' AND %[5]s AND ($1 = '' OR NOT starts_with(%[3]s, $1)) ORDER BY 1`,
		c.id, place, c.name, c.table, where), prefix)
	if err != nil {
		return nil, fmt.Errorf("read %s.%s: %w", c.table, c.name, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (value, error) {
		var v value
		err := row.Scan(&v.id, &v.place, &v.stored)
		return v, err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s.%s: %w", c.table, c.name, err)
	}
	return found, nil
}
