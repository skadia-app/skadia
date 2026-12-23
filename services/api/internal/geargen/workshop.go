package geargen

import (
	"bytes"
	"fmt"
	"reflect"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// WorkshopCatalog adapts the schema to the shared catalog validator.
func (s Schema) WorkshopCatalog() catalog.Registry {
	r := catalog.NewRegistry(s.Templates)
	for _, gt := range s.GearTypes {
		r.AddGearType(gt.Key, catalog.Type{ParentKey: gt.ParentKey, Scope: gt.Scope, AttributeKeys: append([]string{}, gt.AttributeKeys...), Role: gt.DefaultAssignmentRoleKey, Ages: gt.Ages})
	}
	for _, ct := range s.ComponentTypes {
		r.AddComponentType(ct.Key, catalog.Type{ParentKey: ct.ParentKey, AttributeKeys: ct.AttributeKeys, Workshop: ct.Workshop})
	}
	for _, a := range s.Attributes {
		r.AddAttribute(a.Key, catalog.Attribute{ValueType: a.ValueType, OptionSetKey: a.OptionSetKey, UnitGroup: a.UnitGroup})
	}
	for _, ug := range s.UnitGroups {
		r.AddUnits(ug.Key, ug.AllowedUnits)
	}
	for _, os := range s.OptionSets {
		keys := make([]string, len(os.Options))
		for i, opt := range os.Options {
			keys[i] = opt.Key
		}
		r.AddOptions(os.Key, keys)
	}
	return r
}

// writeCatalogLiteral emits typed Go constants for the shared catalog
// definitions. Reflecting the exported fields keeps optional defaults in
// sync with the JSON renderer, including an explicit pointer to zero.
func writeCatalogLiteral(buf *bytes.Buffer, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.Elem().Kind() == reflect.Struct {
			buf.WriteByte('&')
			writeCatalogLiteral(buf, v.Elem())
		} else {
			fmt.Fprintf(buf, "new(%s(%v))", v.Elem().Type(), v.Elem().Interface())
		}
	case reflect.Struct:
		fmt.Fprintf(buf, "%s{\n", v.Type())
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				continue
			}
			fmt.Fprintf(buf, "%s: ", v.Type().Field(i).Name)
			writeCatalogLiteral(buf, v.Field(i))
			buf.WriteString(",\n")
		}
		buf.WriteByte('}')
	case reflect.Slice:
		if values, ok := reflect.TypeAssert[[]string](v); ok {
			buf.WriteString(goStringSlice(values))
			return
		}
		fmt.Fprintf(buf, "%s{\n", v.Type())
		for i := range v.Len() {
			writeCatalogLiteral(buf, v.Index(i))
			buf.WriteString(",\n")
		}
		buf.WriteByte('}')
	default:
		fmt.Fprintf(buf, "%#v", v.Interface())
	}
}
