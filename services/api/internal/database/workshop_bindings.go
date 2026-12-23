package database

import (
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A client may name an earlier posting, measurement series or maintenance
// record without predicting the server's operation IDs. Do not substitute
// text in names, user notes, catalog keys or documentary references.
type operationBindings map[string]string

func (b operationBindings) bind(op *workshop.Operation) error {
	if op.Kind != "service" && op.Kind != "cost" && op.Kind != "move" && op.Kind != "work" {
		return nil
	}
	e, err := workshop.DecodeEffects(*op)
	if err != nil {
		return err
	}
	ref := func(id *string) {
		if dest := b[*id]; dest != "" {
			*id = dest
		}
	}
	refs := func(ids []string) {
		for i := range ids {
			ref(&ids[i])
		}
	}
	if s := e.Service; s != nil {
		if s.Event != nil {
			refs(s.Event.TaskIDs)
		}
		if s.Point != nil {
			ref(&s.Point.SeriesID)
		}
	}
	if c := e.Cost; c != nil {
		if c.Posting != nil {
			ref(&c.Posting.ServiceID)
			ref(&c.Posting.FundingPostingID)
		}
		if c.Decision != nil {
			ref(&c.Decision.PostingID)
		}
		if c.Duplicate != nil {
			ref(&c.Duplicate.CanonicalID)
			ref(&c.Duplicate.DuplicateID)
		}
	}
	for i := range e.Actions {
		a := &e.Actions[i]
		ref(&a.FundingPostingID)
		refs(a.PostingIDs)
		refs(a.TaskIDs)
	}
	op.Data, err = json.Marshal(e)
	return err
}
