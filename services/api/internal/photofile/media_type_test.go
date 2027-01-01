package photofile

import "testing"

func TestDetectMediaType(t *testing.T) {
	const (
		jpeg    = "\xff\xd8\xff\xe0 synthetic"
		unknown = "\x00\x01\x02\x03 synthetic"
		zip     = "PK\x03\x04 synthetic"
	)
	for _, tc := range []struct {
		name, data, filename, want string
		named                      bool
	}{
		{"content before extension", jpeg, "sample.heic", "image/jpeg", false},
		{"content without extension", jpeg, "sample", "image/jpeg", false},
		{"text is no photo", "only some words", "sample.jpg", "text/plain; charset=utf-8", false},
		{"unknown content", unknown, "sample", "application/octet-stream", false},
		{"unknown extension", unknown, "sample.dat", "application/octet-stream", false},
		{"archive without extension", zip, "sample", "application/octet-stream", false},
		{"archive with extension", zip, "sample.heic", "image/heic", true},
		{"empty file", "", "sample.MOV", "video/quicktime", true},
		{"empty file without extension", "", "sample", "application/octet-stream", false},
		{"upper case", unknown, "sample.HEIC", "image/heic", true},
		{"heif", unknown, "sample.heif", "image/heic", true},
		{"jxl", unknown, "sample.jxl", "image/jxl", true},
		{"avif", unknown, "sample.avif", "image/avif", true},
		{"jpg", unknown, "sample.jpg", "image/jpeg", true},
		{"jpeg", unknown, "sample.jpeg", "image/jpeg", true},
		{"png", unknown, "sample.png", "image/png", true},
		{"webp", unknown, "sample.webp", "image/webp", true},
		{"mp4", unknown, "sample.mp4", "video/mp4", true},
		{"m4v", unknown, "sample.m4v", "video/mp4", true},
		{"mov", unknown, "sample.mov", "video/quicktime", true},
		{"avi", unknown, "sample.avi", "video/x-msvideo", true},
		{"mkv", unknown, "sample.mkv", "video/x-matroska", true},
		{"webm", unknown, "sample.webm", "video/webm", true},
	} {
		if got, named := DetectMediaType([]byte(tc.data), tc.filename); got != tc.want || named != tc.named {
			t.Errorf("%s: %s, named %t, want %s, %t", tc.name, got, named, tc.want, tc.named)
		}
	}
}
