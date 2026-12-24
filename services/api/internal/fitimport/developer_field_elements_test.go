package fitimport

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/muktihari/fit/proto"
)

func TestDevFieldElements(t *testing.T) {
	for _, c := range []struct {
		val  proto.Value
		want []any
	}{
		{proto.Value{}, nil},
		{proto.SliceInt8([]int8{}), nil},
		{proto.SliceInt8([]int8{-1, 2}), []any{int8(-1), int8(2)}},
		{proto.SliceUint8([]uint8{1, 255}), []any{uint8(1), uint8(255)}},
		{proto.SliceInt16([]int16{-1, 2}), []any{int16(-1), int16(2)}},
		{proto.SliceUint16([]uint16{1, 2}), []any{uint16(1), uint16(2)}},
		{proto.SliceInt32([]int32{-1, 2}), []any{int32(-1), int32(2)}},
		{proto.SliceUint32([]uint32{1, 2}), []any{uint32(1), uint32(2)}},
		{proto.SliceInt64([]int64{-1, 2}), []any{int64(-1), int64(2)}},
		{proto.SliceUint64([]uint64{1, 2}), []any{uint64(1), uint64(2)}},
		{proto.SliceFloat32([]float32{1.5, 2}), []any{float32(1.5), float32(2)}},
		{proto.SliceFloat64([]float64{1.5, 2}), []any{1.5, 2.0}},
		{proto.Uint16(7), []any{uint16(7)}},
		{proto.String("text"), []any{"text"}},
	} {
		t.Run(fmt.Sprint(c.val.Type(), len(c.want)), func(t *testing.T) {
			var got []any
			for _, elem := range devFieldElements(c.val) {
				got = append(got, elem.Any())
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
}
