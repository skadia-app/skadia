package phash

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math/bits"
	"strings"
	"testing"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

func TestHammingDistance(t *testing.T) {
	tests := []struct {
		name string
		a, b uint64
		want int
	}{
		{"identical", 0xFFFFFFFF, 0xFFFFFFFF, 0},
		{"one bit", 0x0, 0x1, 1},
		{"all different", 0x0, 0xFFFFFFFFFFFFFFFF, 64},
		{"three bits", 0b111, 0b000, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HammingDistance(tt.a, tt.b)
			if got != tt.want {
				t.Errorf("HammingDistance(%x, %x) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
	_ = bits.OnesCount64(0) // ensure import used
}

func TestIsDuplicate(t *testing.T) {
	if !IsDuplicate(0xFF, 0xFE, 3) {
		t.Error("expected duplicate for distance 1")
	}
	if IsDuplicate(0xFF, 0xF0, 3) {
		t.Error("expected not duplicate for distance 4")
	}
}

func TestFindBestMatch(t *testing.T) {
	idx, dist := FindBestMatch(0xFF, []uint64{0, 0xF0, 0xFC, 0xFE}, 3)
	if idx != 3 || dist != 1 {
		t.Fatalf("FindBestMatch = (%d, %d), want (3, 1)", idx, dist)
	}
	idx, dist = FindBestMatch(0xFF, []uint64{0, 0x0F}, 3)
	if idx != -1 || dist != 4 {
		t.Fatalf("FindBestMatch above-threshold = (%d, %d), want (-1, 4)", idx, dist)
	}
	idx, dist = FindBestMatch(0xFF, []uint64{0, 0}, 3)
	if idx != -1 || dist != 65 {
		t.Fatalf("FindBestMatch all-zero = (%d, %d), want (-1, 65)", idx, dist)
	}
}

// makeAsymmetricImage creates a non-square image with 4 distinct visual quadrants
// and a diagonal ramp so every EXIF orientation produces a distinct layout.
func makeAsymmetricImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			var c color.NRGBA
			switch {
			case x < w/2 && y < h/2:
				// Top-left: bright red with horizontal stripes
				v := uint8(230)
				if (y/8)%2 == 0 {
					v = 180
				}
				c = color.NRGBA{R: v, G: 20, B: 20, A: 255}
			case x >= w/2 && y < h/2:
				// Top-right: bright green diagonal blocks
				v := uint8(220)
				if ((x + y) / 10 % 2) == 0 {
					v = 40
				}
				c = color.NRGBA{R: 20, G: v, B: 30, A: 255}
			case x < w/2 && y >= h/2:
				// Bottom-left: bright blue with vertical stripes
				v := uint8(230)
				if (x/8)%2 == 0 {
					v = 60
				}
				c = color.NRGBA{R: 20, G: 30, B: v, A: 255}
			default:
				// Bottom-right: dark charcoal gradient
				g := uint8((x*40)/w + (y*40)/h)
				c = color.NRGBA{R: g, G: g, B: g, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// inverseOrientation returns the EXIF orientation whose transform is the inverse of o.
func inverseOrientation(o int) int {
	switch o {
	case 6:
		return 8
	case 8:
		return 6
	default:
		// 1, 2, 3, 4, 5, 7 are self-inverse involutions.
		return o
	}
}

// injectEXIFOrientation inserts a minimal APP1 EXIF segment right after the JPEG SOI marker.
// When thumbnailOrientation > 0, it also appends an IFD1 entry to verify IFD1 does not override IFD0.
func injectEXIFOrientation(t *testing.T, jpegData []byte, orientation uint16, thumbnailOrientation uint16) []byte {
	t.Helper()
	if len(jpegData) < 2 || jpegData[0] != 0xFF || jpegData[1] != 0xD8 {
		t.Fatal("input is not a valid JPEG (missing SOI)")
	}

	var tiff bytes.Buffer
	// Little-endian TIFF header: "II", 42, offset to IFD0 = 8
	tiff.Write([]byte{'I', 'I'})
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))

	// IFD0: 1 entry (Tag 0x0112 = Orientation, Type 3 = SHORT, Count 1, Value)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, orientation)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0)) // padding to 4 bytes

	if thumbnailOrientation > 0 {
		// Next IFD offset = 8 (header) + 2 (count) + 12 (entry) + 4 (next offset) = 26
		_ = binary.Write(&tiff, binary.LittleEndian, uint32(26))
		// IFD1: 1 entry with thumbnailOrientation
		_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
		_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
		_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
		_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
		_ = binary.Write(&tiff, binary.LittleEndian, thumbnailOrientation)
		_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))
		_ = binary.Write(&tiff, binary.LittleEndian, uint32(0)) // end of IFD chain
	} else {
		_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	}

	exifPayload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(exifPayload) + 2)

	var out bytes.Buffer
	out.Write(jpegData[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(exifPayload)
	out.Write(jpegData[2:])
	return out.Bytes()
}

func TestComputeFromBytes_JPEG(t *testing.T) {
	img := makeAsymmetricImage(96, 64)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	hash, err := ComputeFromBytes(buf.Bytes())
	if err != nil {
		t.Fatalf("ComputeFromBytes: %v", err)
	}
	if hash == 0 {
		t.Error("expected non-zero hash for asymmetric image")
	}

	// Compute(io.Reader) must match ComputeFromBytes exactly.
	readerHash, err := Compute(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if readerHash != hash {
		t.Errorf("Compute() = %x, want %x", readerHash, hash)
	}
}

func TestComputeFromBytes_Formats(t *testing.T) {
	img := makeAsymmetricImage(64, 64)

	t.Run("png", func(t *testing.T) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		h, err := ComputeFromBytes(buf.Bytes())
		if err != nil || h == 0 {
			t.Fatalf("PNG ComputeFromBytes = (%x, %v)", h, err)
		}
	})

	t.Run("gif", func(t *testing.T) {
		var buf bytes.Buffer
		if err := gif.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		h, err := ComputeFromBytes(buf.Bytes())
		if err != nil || h == 0 {
			t.Fatalf("GIF ComputeFromBytes = (%x, %v)", h, err)
		}
	})

	t.Run("bmp", func(t *testing.T) {
		var buf bytes.Buffer
		if err := bmp.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		h, err := ComputeFromBytes(buf.Bytes())
		if err != nil || h == 0 {
			t.Fatalf("BMP ComputeFromBytes = (%x, %v)", h, err)
		}
	})

	t.Run("invalid_bytes", func(t *testing.T) {
		if _, err := ComputeFromBytes([]byte("not an image")); err == nil {
			t.Fatal("expected error for invalid image bytes")
		}
	})

	t.Run("empty_bytes", func(t *testing.T) {
		if _, err := ComputeFromBytes(nil); err == nil {
			t.Fatal("expected error for empty bytes")
		}
	})
}

func TestApplyEXIFOrientation_RoundTripAndPixels(t *testing.T) {
	// 3x2 grid with 6 unique pixel colors so every orientation mapping is verified exactly.
	// Layout:
	//   (0,0)=1  (1,0)=2  (2,0)=3
	//   (0,1)=4  (1,1)=5  (2,1)=6
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	vals := [][]uint8{
		{1, 2, 3},
		{4, 5, 6},
	}
	for y := range 2 {
		for x := range 3 {
			src.SetNRGBA(x, y, color.NRGBA{R: vals[y][x], A: 255})
		}
	}

	readGrid := func(im image.Image) [][]uint8 {
		b := im.Bounds()
		out := make([][]uint8, b.Dy())
		for y := range b.Dy() {
			out[y] = make([]uint8, b.Dx())
			for x := range b.Dx() {
				r, _, _, _ := im.At(b.Min.X+x, b.Min.Y+y).RGBA()
				out[y][x] = uint8(r >> 8)
			}
		}
		return out
	}

	wantGrids := map[int][][]uint8{
		1: {{1, 2, 3}, {4, 5, 6}},
		2: {{3, 2, 1}, {6, 5, 4}},
		3: {{6, 5, 4}, {3, 2, 1}},
		4: {{4, 5, 6}, {1, 2, 3}},
		5: {{1, 4}, {2, 5}, {3, 6}},
		6: {{4, 1}, {5, 2}, {6, 3}},
		7: {{6, 3}, {5, 2}, {4, 1}},
		8: {{3, 6}, {2, 5}, {1, 4}},
	}

	for o := 1; o <= 8; o++ {
		got := applyEXIFOrientation(src, o)
		gotGrid := readGrid(got)
		want := wantGrids[o]
		if len(gotGrid) != len(want) || len(gotGrid[0]) != len(want[0]) {
			t.Fatalf("orientation %d dims = %dx%d, want %dx%d", o, len(gotGrid[0]), len(gotGrid), len(want[0]), len(want))
		}
		for y := range want {
			for x := range want[y] {
				if gotGrid[y][x] != want[y][x] {
					t.Errorf("orientation %d at (%d,%d) = %d, want %d (grid=%v)", o, x, y, gotGrid[y][x], want[y][x], gotGrid)
				}
			}
		}

		// Applying the inverse orientation must restore the exact original pixel grid.
		restored := readGrid(applyEXIFOrientation(got, inverseOrientation(o)))
		for y := range vals {
			for x := range vals[y] {
				if restored[y][x] != vals[y][x] {
					t.Errorf("orientation %d round-trip at (%d,%d) = %d, want %d", o, x, y, restored[y][x], vals[y][x])
				}
			}
		}
	}

	// Verify non-zero Bounds.Min sub-image handling.
	big := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := range 2 {
		for x := range 3 {
			big.SetNRGBA(4+x, 5+y, color.NRGBA{R: vals[y][x], A: 255})
		}
	}
	sub := big.SubImage(image.Rect(4, 5, 7, 7))
	gotSub := readGrid(applyEXIFOrientation(sub, 6))
	want6 := wantGrids[6]
	for y := range want6 {
		for x := range want6[y] {
			if gotSub[y][x] != want6[y][x] {
				t.Errorf("sub-image orientation 6 at (%d,%d) = %d, want %d", x, y, gotSub[y][x], want6[y][x])
			}
		}
	}
}

func TestComputeFromBytes_EXIFOrientationAll8(t *testing.T) {
	canonical := makeAsymmetricImage(96, 64)
	var canonBuf bytes.Buffer
	if err := jpeg.Encode(&canonBuf, canonical, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
	canonHash, err := ComputeFromBytes(canonBuf.Bytes())
	if err != nil {
		t.Fatalf("canonical ComputeFromBytes: %v", err)
	}

	// Prove that rotating without EXIF orientation produces a clearly different hash.
	rotatedRaw := applyEXIFOrientation(canonical, 8)
	var unorientedBuf bytes.Buffer
	if err := jpeg.Encode(&unorientedBuf, rotatedRaw, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
	unorientedHash, err := ComputeFromBytes(unorientedBuf.Bytes())
	if err != nil {
		t.Fatalf("unoriented ComputeFromBytes: %v", err)
	}
	if dist := HammingDistance(canonHash, unorientedHash); dist <= 3 {
		t.Fatalf("expected rotated image without EXIF tag to differ from canonical (dist=%d)", dist)
	}

	// For every EXIF orientation 1..8: physically store the inversely transformed image
	// tagged with EXIF Orientation=o. Auto-orientation must recover the canonical pHash.
	for o := 1; o <= 8; o++ {
		stored := applyEXIFOrientation(canonical, inverseOrientation(o))
		var rawBuf bytes.Buffer
		if err := jpeg.Encode(&rawBuf, stored, &jpeg.Options{Quality: 98}); err != nil {
			t.Fatalf("encode orientation %d: %v", o, err)
		}
		withEXIF := injectEXIFOrientation(t, rawBuf.Bytes(), uint16(o), 0)

		gotHash, err := ComputeFromBytes(withEXIF)
		if err != nil {
			t.Fatalf("orientation %d ComputeFromBytes: %v", o, err)
		}
		if dist := HammingDistance(canonHash, gotHash); dist != 0 {
			t.Errorf("orientation %d: HammingDistance(canon=%016x, got=%016x) = %d, want 0", o, canonHash, gotHash, dist)
		}
	}

	// Verify IFD1 thumbnail orientation does not override IFD0 orientation.
	stored6 := applyEXIFOrientation(canonical, inverseOrientation(6))
	var buf6 bytes.Buffer
	if err := jpeg.Encode(&buf6, stored6, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
	withIFD1 := injectEXIFOrientation(t, buf6.Bytes(), 6, 3)
	gotIFD1Hash, err := ComputeFromBytes(withIFD1)
	if err != nil {
		t.Fatalf("IFD1 test ComputeFromBytes: %v", err)
	}
	if dist := HammingDistance(canonHash, gotIFD1Hash); dist != 0 {
		t.Errorf("IFD1 thumbnail orientation leaked into IFD0: dist=%d", dist)
	}

	// Out-of-range EXIF orientation (e.g. 9) must gracefully fall back to identity.
	withInvalidOrient := injectEXIFOrientation(t, canonBuf.Bytes(), 9, 0)
	gotInvalid, err := ComputeFromBytes(withInvalidOrient)
	if err != nil {
		t.Fatalf("invalid orientation fallback error: %v", err)
	}
	if gotInvalid != canonHash {
		t.Errorf("invalid orientation fallback hash=%016x, want %016x", gotInvalid, canonHash)
	}

	// Trailing corrupt EXIF tags after a valid IFD0/Orientation must not discard it.
	withCorruptTail := injectEXIFOrientationWithCorruptTail(t, buf6.Bytes(), 6)
	gotCorruptTail, err := ComputeFromBytes(withCorruptTail)
	if err != nil {
		t.Fatalf("corrupt tail EXIF ComputeFromBytes: %v", err)
	}
	if dist := HammingDistance(canonHash, gotCorruptTail); dist != 0 {
		t.Errorf("corrupt trailing EXIF tag discarded valid IFD0 orientation: dist=%d", dist)
	}
}

func injectEXIFOrientationWithCorruptTail(t *testing.T, jpegData []byte, orientation uint16) []byte {
	t.Helper()
	var tiff bytes.Buffer
	tiff.Write([]byte{'I', 'I'})
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))

	// IFD0: 2 entries — valid Orientation (0x0112), followed by a corrupt tag (0x010F Make)
	// whose value offset points past EOF.
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, orientation)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))

	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x010F))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(99)) // invalid EXIF type
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(100))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0x7FFFFFFF))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))

	exifPayload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(exifPayload) + 2)

	var out bytes.Buffer
	out.Write(jpegData[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(exifPayload)
	out.Write(jpegData[2:])
	return out.Bytes()
}

func injectPNGEXIFOrientation(t *testing.T, pngData []byte, orientation uint16) []byte {
	t.Helper()
	// PNG ends with 12-byte IEND chunk (0x00000000 "IEND" CRC).
	if len(pngData) < 20 {
		t.Fatal("invalid PNG")
	}
	var tiffBuf bytes.Buffer
	tiffBuf.Write([]byte{'I', 'I'})
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint16(3))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, orientation)
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&tiffBuf, binary.LittleEndian, uint32(0))

	chunkType := []byte("eXIf")
	chunkData := tiffBuf.Bytes()
	crc := crc32.NewIEEE()
	_, _ = crc.Write(chunkType)
	_, _ = crc.Write(chunkData)

	var out bytes.Buffer
	out.Write(pngData[:len(pngData)-12])
	_ = binary.Write(&out, binary.BigEndian, uint32(len(chunkData)))
	out.Write(chunkType)
	out.Write(chunkData)
	_ = binary.Write(&out, binary.BigEndian, crc.Sum32())
	out.Write(pngData[len(pngData)-12:])
	return out.Bytes()
}

func patchTIFFOrientation(t *testing.T, tiffData []byte, orientation uint16) []byte {
	t.Helper()
	// golang.org/x/image/tiff writes a Little-Endian TIFF with IFD0 at the offset
	// stored in bytes 4..7 and tags in ascending tag-ID order.
	if len(tiffData) < 8 || tiffData[0] != 'I' || tiffData[1] != 'I' {
		t.Fatal("expected little-endian TIFF from tiff.Encode")
	}
	ifdOff := int(binary.LittleEndian.Uint32(tiffData[4:8]))
	count := int(binary.LittleEndian.Uint16(tiffData[ifdOff : ifdOff+2]))
	var entries [][]byte
	inserted := false
	orientEntry := make([]byte, 12)
	binary.LittleEndian.PutUint16(orientEntry[0:2], 0x0112)
	binary.LittleEndian.PutUint16(orientEntry[2:4], 3) // SHORT
	binary.LittleEndian.PutUint32(orientEntry[4:8], 1)
	binary.LittleEndian.PutUint16(orientEntry[8:10], orientation)

	for i := range count {
		start := ifdOff + 2 + i*12
		entry := append([]byte(nil), tiffData[start:start+12]...)
		tag := binary.LittleEndian.Uint16(entry[0:2])
		if tag == 0x0112 {
			entries = append(entries, orientEntry)
			inserted = true
			continue
		}
		if !inserted && tag > 0x0112 {
			entries = append(entries, orientEntry)
			inserted = true
		}
		entries = append(entries, entry)
	}
	if !inserted {
		entries = append(entries, orientEntry)
	}

	// Append the rebuilt IFD at the end of the original TIFF so all existing
	// tag value offsets (e.g. BitsPerSample, XResolution) stay untouched.
	out := append([]byte(nil), tiffData...)
	newIFDOff := uint32(len(out))
	binary.LittleEndian.PutUint32(out[4:8], newIFDOff)

	var tail bytes.Buffer
	_ = binary.Write(&tail, binary.LittleEndian, uint16(len(entries)))
	for _, e := range entries {
		tail.Write(e)
	}
	_ = binary.Write(&tail, binary.LittleEndian, uint32(0))
	return append(out, tail.Bytes()...)
}

func TestComputeFromBytes_EXIFOrientationPNGAndTIFF(t *testing.T) {
	canonical := makeAsymmetricImage(96, 64)
	var canonPNG bytes.Buffer
	if err := png.Encode(&canonPNG, canonical); err != nil {
		t.Fatal(err)
	}
	canonHash, err := ComputeFromBytes(canonPNG.Bytes())
	if err != nil {
		t.Fatalf("canonical PNG ComputeFromBytes: %v", err)
	}

	stored6 := applyEXIFOrientation(canonical, inverseOrientation(6))

	t.Run("png_eXIf", func(t *testing.T) {
		var raw bytes.Buffer
		if err := png.Encode(&raw, stored6); err != nil {
			t.Fatal(err)
		}
		withEXIF := injectPNGEXIFOrientation(t, raw.Bytes(), 6)
		gotHash, err := ComputeFromBytes(withEXIF)
		if err != nil {
			t.Fatalf("PNG eXIf ComputeFromBytes: %v", err)
		}
		if dist := HammingDistance(canonHash, gotHash); dist != 0 {
			t.Errorf("PNG eXIf orientation 6 dist=%d, want 0", dist)
		}
	})

	t.Run("tiff_orientation", func(t *testing.T) {
		var raw bytes.Buffer
		if err := tiff.Encode(&raw, stored6, nil); err != nil {
			t.Fatal(err)
		}
		withOrient := patchTIFFOrientation(t, raw.Bytes(), 6)
		gotHash, err := ComputeFromBytes(withOrient)
		if err != nil {
			t.Fatalf("TIFF ComputeFromBytes: %v", err)
		}
		if dist := HammingDistance(canonHash, gotHash); dist != 0 {
			t.Errorf("TIFF orientation 6 dist=%d, want 0", dist)
		}
	})
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestCompute_GuardsAndEdgeCases(t *testing.T) {
	t.Run("reader_error", func(t *testing.T) {
		_, err := Compute(failingReader{})
		if err == nil || !strings.Contains(err.Error(), "read image") {
			t.Fatalf("expected read image error, got %v", err)
		}
	})

	t.Run("size_limit", func(t *testing.T) {
		_, err := Compute(io.LimitReader(zeroReader{}, maxImageBytes+1))
		if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
			t.Fatalf("expected size limit error, got %v", err)
		}
	})

	t.Run("decompression_bomb_pixel_limit", func(t *testing.T) {
		// Minimal valid PNG signature + IHDR declaring 20000x20000 (400 MP > 100 MP limit).
		var pngBomb bytes.Buffer
		pngBomb.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
		ihdr := make([]byte, 13)
		binary.BigEndian.PutUint32(ihdr[0:4], 20000)
		binary.BigEndian.PutUint32(ihdr[4:8], 20000)
		ihdr[8] = 8 // bit depth
		ihdr[9] = 2 // RGB
		_ = binary.Write(&pngBomb, binary.BigEndian, uint32(len(ihdr)))
		pngBomb.WriteString("IHDR")
		pngBomb.Write(ihdr)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte("IHDR"))
		_, _ = crc.Write(ihdr)
		_ = binary.Write(&pngBomb, binary.BigEndian, crc.Sum32())

		_, err := ComputeFromBytes(pngBomb.Bytes())
		if err == nil || !strings.Contains(err.Error(), "exceed limit") {
			t.Fatalf("expected pixel limit error, got %v", err)
		}
	})

	t.Run("orientationInt_types", func(t *testing.T) {
		if v, ok := orientationInt(uint8(6)); !ok || v != 6 {
			t.Errorf("orientationInt(uint8(6)) = (%d, %v)", v, ok)
		}
		if v, ok := orientationInt(int8(3)); !ok || v != 3 {
			t.Errorf("orientationInt(int8(3)) = (%d, %v)", v, ok)
		}
		if _, ok := orientationInt("6"); ok {
			t.Error("expected string to fail orientationInt")
		}
	})

	t.Run("exifImageFormat_mapping", func(t *testing.T) {
		for _, name := range []string{"jpeg", "png", "webp", "tiff"} {
			f, ok := exifImageFormat(name)
			if !ok || !strings.EqualFold(f.String(), name) {
				t.Errorf("exifImageFormat(%q) = (%v, %v)", name, f, ok)
			}
		}
		if _, ok := exifImageFormat("gif"); ok {
			t.Error("expected gif to return ok=false")
		}
	})
}
