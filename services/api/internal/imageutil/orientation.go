package imageutil

import (
	"bytes"
	"image"
	"image/color"
	"strings"

	"github.com/bep/imagemeta"
)

func exifImageFormat(format string) (imagemeta.ImageFormat, bool) {
	switch format {
	case "jpeg", "png", "webp", "tiff":
		for f := imagemeta.ImageFormatAuto + 1; f <= imagemeta.PEF; f++ {
			if strings.EqualFold(f.String(), format) {
				return f, true
			}
		}
	}
	return imagemeta.ImageFormatAuto, false
}

// ReadEXIFOrientation returns the EXIF orientation (IFD0 tag 0x0112, 1..8) of
// an image in the given format, named as image.DecodeConfig names it. It is 1
// (upright) for an image without one and for formats not read here.
func ReadEXIFOrientation(data []byte, format string) int {
	imgFmt, ok := exifImageFormat(format)
	if !ok {
		return 1
	}

	orientation := 1
	found := false
	_, _ = imagemeta.Decode(imagemeta.Options{
		R:           bytes.NewReader(data),
		ImageFormat: imgFmt,
		Sources:     imagemeta.EXIF,
		ShouldHandleTag: func(ti imagemeta.TagInfo) bool {
			return ti.Namespace == "IFD0" && ti.Tag == "Orientation"
		},
		HandleTag: func(info imagemeta.TagInfo) error {
			if v, ok := orientationInt(info.Value); ok && v >= 1 && v <= 8 {
				orientation = v
				found = true
				return imagemeta.ErrStopWalking
			}
			return nil
		},
	})
	if !found {
		return 1
	}
	return orientation
}

func orientationInt(v any) (int, bool) {
	switch n := v.(type) {
	case uint8:
		return int(n), true
	case int8:
		return int(n), true
	case uint16:
		return int(n), true
	case int:
		return n, true
	case uint:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case uint32:
		return int(n), true
	case int64:
		return int(n), true
	case uint64:
		return int(n), true
	default:
		return 0, false
	}
}

func orientedCoords(x, y, w, h, orientation int) (int, int) {
	switch orientation {
	case 2: // flip horizontal
		return w - 1 - x, y
	case 3: // rotate 180
		return w - 1 - x, h - 1 - y
	case 4: // flip vertical
		return x, h - 1 - y
	case 5: // transpose (flip horizontal + rotate 270 CW)
		return y, x
	case 6: // rotate 90 CW
		return h - 1 - y, x
	case 7: // transverse (flip horizontal + rotate 90 CW)
		return h - 1 - y, w - 1 - x
	case 8: // rotate 270 CW (90 CCW)
		return y, w - 1 - x
	default:
		return x, y
	}
}

// ApplyEXIFOrientation transforms img according to EXIF 2.32 Orientation values 2..8
// into a single destination *image.NRGBA without an intermediate full-frame copy.
func ApplyEXIFOrientation(img image.Image, orientation int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 || orientation <= 1 || orientation > 8 {
		return img
	}

	var dst *image.NRGBA
	if orientation >= 5 {
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
	} else {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}

	if src, ok := img.(*image.NRGBA); ok {
		for y := range h {
			srcRow := y * src.Stride
			for x := range w {
				dx, dy := orientedCoords(x, y, w, h, orientation)
				si := srcRow + x*4
				di := dy*dst.Stride + dx*4
				copy(dst.Pix[di:di+4], src.Pix[si:si+4])
			}
		}
		return dst
	}

	for y := range h {
		sy := b.Min.Y + y
		for x := range w {
			dx, dy := orientedCoords(x, y, w, h, orientation)
			c := color.NRGBAModel.Convert(img.At(b.Min.X+x, sy)).(color.NRGBA)
			di := dy*dst.Stride + dx*4
			dst.Pix[di] = c.R
			dst.Pix[di+1] = c.G
			dst.Pix[di+2] = c.B
			dst.Pix[di+3] = c.A
		}
	}
	return dst
}
