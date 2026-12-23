package catalog

import (
	"fmt"
)

func (r Registry) Validate() error {
	if r.duplicate != "" {
		return fmt.Errorf("workshop catalog: %s", r.duplicate)
	}
	for key := range r.GearTypes {
		if err := validateParents(r.GearTypes, key); err != nil {
			return err
		}
	}
	for key := range r.ComponentTypes {
		if err := validateParents(r.ComponentTypes, key); err != nil {
			return err
		}
	}
	return nil
}

func validateParents(types map[string]Type, key string) error {
	for range len(types) {
		t, ok := types[key]
		if !ok {
			return fmt.Errorf("unknown parent %q", key)
		}
		if t.ParentKey == "" {
			return nil
		}
		key = t.ParentKey
	}
	return fmt.Errorf("unknown or cyclic parent %q", key)
}
