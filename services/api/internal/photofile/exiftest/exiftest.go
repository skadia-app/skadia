// Package exiftest builds photos with EXIF data for tests.
package exiftest

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

// Tags are the EXIF values of a photo. Empty ones are left out.
type Tags struct {
	Original       string // DateTimeOriginal, such as "2026:05:10 14:30:00"
	OriginalOffset string // OffsetTimeOriginal, such as "+02:00"
	Changed        string // DateTime
	ChangedOffset  string // OffsetTime
	Place          *[2]float64
}

// JPEG adds tags to a JPEG image without EXIF data.
func JPEG(t testing.TB, image []byte, tags Tags) []byte {
	t.Helper()
	if !bytes.HasPrefix(image, []byte{0xff, 0xd8}) {
		t.Fatal("no JPEG image")
	}
	exif := append([]byte("Exif\x00\x00"), tags.tiff()...)
	out := append([]byte{0xff, 0xd8, 0xff, 0xe1}, be16(len(exif)+2)...)
	return append(append(out, exif...), image[2:]...)
}

// HEIC returns a HEIC container that holds tags but no picture.
func HEIC(tags Tags) []byte {
	exif := append(append(be32(6), "Exif\x00\x00"...), tags.tiff()...)
	ftyp := box("ftyp", []byte("heic\x00\x00\x00\x00mif1heic"))
	// One item with the ID 1, of the type Exif and without a name.
	infe := box("infe", []byte("\x02\x00\x00\x00\x00\x01\x00\x00Exif\x00"))
	iinf := box("iinf", append([]byte{0, 0, 0, 0, 0, 1}, infe...))
	meta := func(offset int) []byte {
		// Offset and length take four bytes each. The item has one extent.
		iloc := append([]byte{0, 0, 0, 0, 0x44, 0, 0, 1, 0, 1, 0, 0, 0, 1}, be32(offset)...)
		return box("meta", append([]byte{0, 0, 0, 0}, append(iinf, box("iloc", append(iloc, be32(len(exif))...))...)...))
	}
	head := len(ftyp) + len(meta(0)) + 8
	return append(append(ftyp, meta(head)...), box("mdat", exif)...)
}

func box(name string, body []byte) []byte {
	return append(append(be32(len(body)+8), name...), body...)
}

type entry struct {
	tag, kind uint16
	count     int
	value     []byte
}

func ascii(tag uint16, value string) entry {
	return entry{tag, 2, len(value) + 1, append([]byte(value), 0)}
}

func (tags Tags) tiff() []byte {
	var main, exif, gps []entry
	add := func(to *[]entry, tag uint16, value string) {
		if value != "" {
			*to = append(*to, ascii(tag, value))
		}
	}
	add(&main, 0x0132, tags.Changed)
	add(&exif, 0x9003, tags.Original)
	add(&exif, 0x9010, tags.ChangedOffset)
	add(&exif, 0x9011, tags.OriginalOffset)
	if tags.Place != nil {
		for i, ref := range []string{"NS", "EW"} {
			value, side := tags.Place[i], ref[:1]
			if value < 0 {
				side = ref[1:]
			}
			gps = append(gps, ascii(uint16(1+2*i), side), entry{uint16(2 + 2*i), 5, 3, degrees(math.Abs(value))})
		}
	}
	out := append([]byte("MM\x00\x2a"), be32(8)...)
	// The directories follow each other. Their lengths are known without the pointers.
	pointers := func(exifAt, gpsAt int) []entry {
		return append(append([]entry(nil), main...), entry{0x8769, 4, 1, be32(exifAt)}, entry{0x8825, 4, 1, be32(gpsAt)})
	}
	exifAt := len(out) + len(directory(0, pointers(0, 0)))
	gpsAt := exifAt + len(directory(0, exif))
	out = append(out, directory(len(out), pointers(exifAt, gpsAt))...)
	out = append(out, directory(exifAt, exif)...)
	return append(out, directory(gpsAt, gps)...)
}

// directory encodes an IFD that starts at the offset at, with its long values
// behind it.
func directory(at int, entries []entry) []byte {
	out, values := be16(len(entries)), []byte(nil)
	valuesAt := at + 2 + 12*len(entries) + 4
	for _, e := range entries {
		out = append(append(append(out, be16(int(e.tag))...), be16(int(e.kind))...), be32(e.count)...)
		if len(e.value) <= 4 {
			out = append(out, append(e.value, make([]byte, 4-len(e.value))...)...)
			continue
		}
		out = append(out, be32(valuesAt+len(values))...)
		values = append(values, e.value...)
	}
	return append(append(out, be32(0)...), values...)
}

// degrees encodes an angle as degrees, minutes and millionths of a second.
func degrees(value float64) []byte {
	total := int(math.Round(value * 3600e6))
	var out []byte
	for _, part := range [][2]int{{total / 3600e6, 1}, {total / 60e6 % 60, 1}, {total % 60e6, 1e6}} {
		out = append(append(out, be32(part[0])...), be32(part[1])...)
	}
	return out
}

func be16(value int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(value)) }
func be32(value int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(value)) }
