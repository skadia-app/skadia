package model

import "encoding/json"

// Optional is a field of a partial update that tells a missing key from null.
// The zero value means that the key was missing and the stored value stays. Set
// with a nil Value means null, which removes the stored value.
type Optional[T any] struct {
	Set   bool
	Value *T
}

// OptionalValue is a field set to value.
func OptionalValue[T any](value T) Optional[T] {
	return Optional[T]{Set: true, Value: &value}
}

// OptionalNull is a field set to null.
func OptionalNull[T any]() Optional[T] {
	return Optional[T]{Set: true}
}

// UnmarshalJSON is called only for a key that is present, also when it is null.
func (o *Optional[T]) UnmarshalJSON(data []byte) error {
	var value *T
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*o = Optional[T]{Set: true, Value: value}
	return nil
}
