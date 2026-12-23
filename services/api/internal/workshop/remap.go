package workshop

import "fmt"

// ReferenceMapper returns the ID a record of the kind has in this account.
type ReferenceMapper func(kind, id string) (string, error)

// remapper replaces the IDs in typed reference fields. It keeps the first
// error and then leaves all further fields alone.
type remapper struct {
	resolve ReferenceMapper
	err     error
}

func (r *remapper) required(kind string, id *string) {
	if r.err == nil {
		*id, r.err = r.resolve(kind, *id)
	}
}

// ref leaves an absent reference empty.
func (r *remapper) ref(kind string, ids ...*string) {
	for _, id := range ids {
		if *id != "" {
			r.required(kind, id)
		}
	}
}

func (r *remapper) refs(kind string, ids []string) {
	for i := range ids {
		r.ref(kind, &ids[i])
	}
}

func (r *remapper) target(t *Target) { r.ref(t.Kind, &t.ID) }

// records skips journal entries, which keep their identity in every account.
func (r *remapper) records(refs ...*LegacyReference) {
	for _, ref := range refs {
		if ref.Kind != operationRecord {
			r.ref(ref.Kind, &ref.ID)
		}
	}
}

func (r *remapper) choices(choices []ConversionChoice) {
	for i := range choices {
		r.records(&choices[i].Source, &choices[i].Target)
	}
}

func (r *remapper) nested(remap func(ReferenceMapper) error) {
	if r.err == nil {
		r.err = remap(r.resolve)
	}
}

// journalID resolves the source record inside a journal identity. Only
// kinds the caller's field can name are accepted; native ones stay as they are.
func (r *remapper) journalID(id *string, accepts func(kind string) bool) {
	if r.err != nil {
		return
	}
	ref, err := ParseLegacyID(*id)
	if err != nil || ref == nil {
		r.err = err
		return
	}
	if !accepts(ref.Kind) {
		r.err = fmt.Errorf("invalid legacy reference")
		return
	}
	if r.required(ref.Kind, &ref.ID); r.err == nil {
		*id = ref.JournalID()
	}
}

func (r *remapper) tasks(ids []string) {
	for i := range ids {
		r.journalID(&ids[i], func(kind string) bool { return kind == legacyInterval })
	}
}

func (r *remapper) postings(ids ...*string) {
	for _, id := range ids {
		r.journalID(id, legacyCostKind)
	}
}
