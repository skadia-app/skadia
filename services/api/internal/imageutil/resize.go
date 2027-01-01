// Package imageutil provides shared image processing utilities for Skadia.
package imageutil

import (
	"bytes"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png" // register PNG decoder

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// Resize scales an image to fit within maxW × maxH while preserving its aspect
// ratio. It returns (nil, nil) if the image already fits (no upscaling). The
// result is a JPEG of the given quality (1-100), turned upright as its EXIF
// orientation says, with transparent areas on white.
func Resize(data []byte, maxW, maxH, quality int) ([]byte, error) {
	return resize(data, maxW, maxH, quality, false)
}

// resize is Resize. With always set, an image that already fits is converted
// at its own size.
func resize(data []byte, maxW, maxH, quality int, always bool) ([]byte, error) {
	src, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	orientation := ReadEXIFOrientation(data, format)
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if orientation >= 5 {
		// The image lies on its side, so the limits change places.
		maxW, maxH = maxH, maxW
	}
	scale := min(float64(maxW)/float64(w), float64(maxH)/float64(h))
	if scale >= 1 {
		if !always {
			return nil, nil
		}
		scale = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))))
	// JPEG knows no transparency. Without a background it would turn black.
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.BiLinear.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

	var buf bytes.Buffer
	// Turning the small image costs less than turning the original.
	if err := jpeg.Encode(&buf, ApplyEXIFOrientation(dst, orientation), &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
