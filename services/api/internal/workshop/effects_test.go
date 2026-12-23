package workshop

import "testing"

func TestDecodeStrictAcceptsOneKnownValue(t *testing.T) {
	for data, valid := range map[string]bool{
		`{"zone":"UTC"}`:           true,
		` {"zone":"UTC"} `:         true,
		`{"zone":"UTC","other":1}`: false,
		`{"zone":"UTC"}{}`:         false,
		`{"zone":1}`:               false,
		``:                         false,
	} {
		var dst struct {
			Zone string `json:"zone"`
		}
		if err := DecodeStrict([]byte(data), &dst); (err == nil) != valid {
			t.Errorf("%q: %v", data, err)
		}
	}
}
