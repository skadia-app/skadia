package reencrypt

import (
	"context"
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// errAddressMissing is the reason why the key of a model role has no place.
var errAddressMissing = errors.New("the model role has no usable address")

// Usage tells which keys the stored values need. It contains no key and nothing
// derived from one.
type Usage struct {
	// CanStore is false without a key to store values with.
	CanStore bool       `json:"can_store"`
	Keys     []KeyUsage `json:"keys"`
	// Outdated counts the readable values that are not stored with the current key.
	Outdated int `json:"outdated"`
	// Settled is true once this process has done all its runs. What is outdated
	// then stays so until the next start.
	Settled bool `json:"settled"`
	// Failing is true if the last run ended early or could not update every value.
	// Unless Settled, the next one follows after ten minutes.
	Failing  bool            `json:"failing"`
	Unusable []UnusableStore `json:"unusable"`
}

// KeyUsage is a configured key with the number of values that need it.
type KeyUsage struct {
	Variables []secretstore.Variable `json:"variables"`
	Current   bool                   `json:"current"`
	Values    int                    `json:"values"`
}

// UnusableStore counts the values of a table that no configured key makes usable,
// by reason.
type UnusableStore struct {
	Store string `json:"store"`
	// NoKey: no configured key decrypts the value.
	NoKey int `json:"no_key"`
	// Misplaced: the key is known, but the value belongs elsewhere or is damaged.
	Misplaced int `json:"misplaced"`
	// NoAddress: a model role without the address its key was entered for.
	NoAddress int `json:"no_address"`
}

// Usage reads and decrypts every stored value.
func (s *Service) Usage(ctx context.Context) (Usage, error) {
	ctx = dbaccount.System(ctx, dbaccount.Rekey)
	usage := Usage{CanStore: s.secrets.CanSeal(), Keys: []KeyUsage{}, Settled: s.settled.Load(), Failing: s.failing.Load(), Unusable: []UnusableStore{}}
	for _, k := range s.secrets.Keys() {
		usage.Keys = append(usage.Keys, KeyUsage{Variables: k.Variables, Current: k.Current})
	}
	for _, c := range columns {
		values, err := c.values(ctx, s.pool, "")
		if err != nil {
			return Usage{}, err
		}
		for _, v := range values {
			place, err := c.binding(v.id, v.place)
			key := 0
			if err == nil {
				key, err = s.secrets.KeyOf(place, v.stored)
			}
			if err != nil {
				usage.addUnusable(c.table, err)
				continue
			}
			usage.Keys[key].Values++
			if usage.CanStore && !usage.Keys[key].Current {
				usage.Outdated++
			}
		}
	}
	return usage, nil
}

func (u *Usage) addUnusable(table string, reason error) {
	// The columns of a table follow each other.
	if n := len(u.Unusable); n == 0 || u.Unusable[n-1].Store != table {
		u.Unusable = append(u.Unusable, UnusableStore{Store: table})
	}
	store := &u.Unusable[len(u.Unusable)-1]
	switch {
	case errors.Is(reason, errAddressMissing):
		store.NoAddress++
	case errors.Is(reason, secretstore.ErrMisplaced):
		store.Misplaced++
	default:
		store.NoKey++
	}
}
