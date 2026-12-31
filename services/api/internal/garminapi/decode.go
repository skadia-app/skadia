package garminapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
)

// Date is a day and Time a time as text. The description shows an object with a
// time in UTC and a local day for these fields, but where it could be tried
// Garmin answers with text, so both are read. Of an object, Date keeps the local
// day and Time the time, each the other one if its own is missing.
type (
	Date string
	Time string
)

func (d *Date) UnmarshalJSON(raw []byte) error {
	text, at, day := textOrParts(raw)
	*d = Date(cmp.Or(text, day, at))
	return nil
}

func (t *Time) UnmarshalJSON(raw []byte) error {
	text, at, day := textOrParts(raw)
	*t = Time(cmp.Or(text, at, day))
	return nil
}

func textOrParts(raw []byte) (text, at, day string) {
	if json.Unmarshal(raw, &text) == nil {
		return text, "", ""
	}
	var parts struct{ Date, LocalDate string }
	_ = json.Unmarshal(raw, &parts)
	return "", parts.Date, parts.LocalDate
}

// decode reads JSON into the zero value of a type of this package. A value of
// another type than its field counts as missing: Garmin's description is wrong
// for some fields, and one of them must not make the whole answer useless.
func decode(raw []byte, into any) error {
	err := json.Unmarshal(raw, into)
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
		return err
	}
	// The decoder has set such a field to 0 instead of leaving it out.
	var answer any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		return err
	}
	target := reflect.ValueOf(into).Elem()
	if raw, err = json.Marshal(withoutMismatches(answer, target.Type())); err != nil {
		return err
	}
	target.SetZero()
	return json.Unmarshal(raw, into)
}

// withoutMismatches returns value with nil for everything in it that does not
// fit into typ.
func withoutMismatches(value any, typ reflect.Type) any {
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		return value
	}
	switch value := value.(type) {
	case map[string]any:
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch typ.Kind() {
		case reflect.Struct:
			for field := range typ.Fields() {
				cleanField(value, field)
			}
			return value
		case reflect.Map:
			for name, part := range value {
				value[name] = withoutMismatches(part, typ.Elem())
			}
			return value
		}
		return nil
	case []any:
		if typ.Kind() != reflect.Slice {
			return nil
		}
		for i, part := range value {
			value[i] = withoutMismatches(part, typ.Elem())
		}
		return value
	}
	raw, err := json.Marshal(value)
	if err != nil || json.Unmarshal(raw, reflect.New(typ).Interface()) != nil {
		return nil
	}
	return value
}

// cleanField applies withoutMismatches to the values of a field. Like the
// decoder it accepts the name in another case.
func cleanField(object map[string]any, field reflect.StructField) {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	for key, part := range object {
		if strings.EqualFold(key, name) {
			object[key] = withoutMismatches(part, field.Type)
		}
	}
}
