package model

import "testing"

func TestDeviceManufacturerFamily(t *testing.T) {
	cases := map[int]int{
		-1: 1, 0: 1, 1: 1, 13: 1, 14: 1, 89: 1, 65535: 1,
		-2: -2, 2: 2, 7: 7, 15: 15, 32: 32, 255: 255, 65534: 65534,
	}
	for in, want := range cases {
		if got := DeviceManufacturerFamily(in); got != want {
			t.Errorf("DeviceManufacturerFamily(%d) = %d, want %d", in, got, want)
		}
	}
}
