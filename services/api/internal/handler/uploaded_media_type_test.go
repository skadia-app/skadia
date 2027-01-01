package handler

import "testing"

func TestUploadedMediaType(t *testing.T) {
	const refused = "application/octet-stream"
	for _, tc := range []struct{ name, data, filename, want string }{
		{"content", "\xff\xd8\xff\xe0 synthetic", "sample.dat", "image/jpeg"},
		{"HEIC by its name", "\x00\x01\x02\x03", "sample.HEIC", "image/heic"},
		{"video by its name", "\x00\x01\x02\x03", "sample.mov", "video/quicktime"},
		{"JPEG only by its name", "\x00\x01\x02\x03", "sample.jpg", refused},
		{"PNG only by its name", "\x00\x01\x02\x03", "sample.png", refused},
		{"WebP only by its name", "\x00\x01\x02\x03", "sample.webp", refused},
		{"empty file", "", "sample.heic", refused},
	} {
		if got := uploadedMediaType([]byte(tc.data), tc.filename); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
