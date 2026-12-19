// Package phash provides perceptual image hashing for photo duplicate detection.
// Uses DCT-based 64-bit PerceptionHash from goimagehash.
// Threshold: ≤3 bits Hamming distance = duplicate (configurable per user).
package phash

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math/bits"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bep/imagemeta"
	"github.com/corona10/goimagehash"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	// maxImageBytes caps single-image stream reads in Compute to avoid unbounded
	// buffering of non-image or malicious inputs.
	maxImageBytes int64 = 100 << 20 // 100 MiB
	// maxImagePixels guards image.Decode against decompression bombs.
	maxImagePixels int64 = 100_000_000 // 100 MP
)

// HammingDistance returns the number of differing bits between two 64-bit hashes.
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// IsDuplicate returns true if hamming distance is within threshold.
func IsDuplicate(a, b uint64, threshold int) bool {
	return HammingDistance(a, b) <= threshold
}

// Compute calculates the 64-bit perceptual hash from an image reader.
// EXIF orientation (IFD0 tag 0x0112, values 1..8) is applied before hashing.
func Compute(r io.Reader) (uint64, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxImageBytes+1))
	if err != nil {
		return 0, fmt.Errorf("read image: %w", err)
	}
	if int64(len(data)) > maxImageBytes {
		return 0, fmt.Errorf("image exceeds maximum size of %d bytes", maxImageBytes)
	}
	return ComputeFromBytes(data)
}

// ComputeFromBytes calculates pHash from raw image bytes.
// EXIF orientation (IFD0 tag 0x0112, values 1..8) is applied before hashing.
func ComputeFromBytes(data []byte) (uint64, error) {
	img, err := decodeAndOrient(data)
	if err != nil {
		return 0, fmt.Errorf("decode image: %w", err)
	}
	return computeFromImage(img)
}

func decodeAndOrient(data []byte) (image.Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, fmt.Errorf("image dimensions %dx%d exceed limit of %d pixels", cfg.Width, cfg.Height, maxImagePixels)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	orientation := readEXIFOrientation(data, format)
	if orientation <= 1 || orientation > 8 {
		return img, nil
	}
	return applyEXIFOrientation(img, orientation), nil
}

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

func readEXIFOrientation(data []byte, format string) int {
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

// applyEXIFOrientation transforms img according to EXIF 2.32 Orientation values 2..8
// into a single destination *image.NRGBA without an intermediate full-frame copy.
func applyEXIFOrientation(img image.Image, orientation int) image.Image {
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

// ComputeViaFFmpeg decodes any format (HEIC, JXL, etc.) via ffmpeg pipe, then computes pHash.
func ComputeViaFFmpeg(data []byte) (uint64, error) {
	img, err := decodeViaFFmpeg(context.Background(), data, "")
	if err != nil {
		return 0, err
	}
	return computeFromImage(img)
}

// ComputeViaFFmpegWithExt decodes via a temporary file with the original extension.
func ComputeViaFFmpegWithExt(data []byte, ext string) (uint64, error) {
	return ComputeViaFFmpegWithExtContext(context.Background(), data, ext)
}

// ComputeViaFFmpegWithExtContext hashes an image while observing cancellation.
func ComputeViaFFmpegWithExtContext(ctx context.Context, data []byte, ext string) (uint64, error) {
	img, err := decodeViaFFmpeg(ctx, data, ext)
	if err != nil {
		return 0, err
	}
	return computeFromImage(img)
}

// ComputeVideoFrame extracts a frame at the given timestamp and computes pHash.
func ComputeVideoFrame(videoData []byte, atSeconds float64) (uint64, error) {
	return computeVideoFrameContext(context.Background(), videoData, atSeconds)
}

func computeVideoFrameContext(ctx context.Context, videoData []byte, atSeconds float64) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-ss", fmt.Sprintf("%.2f", atSeconds),
		"-i", "pipe:0",
		"-frames:v", "1",
		"-f", "image2pipe",
		"-vcodec", "png",
		"pipe:1",
	)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = bytes.NewReader(videoData)
	var out bytes.Buffer
	cmd.Stdout = &out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("ffmpeg video frame: %w: %s", err, stderr.String())
	}
	img, _, err := image.Decode(&out)
	if err != nil {
		return 0, fmt.Errorf("decode video frame: %w", err)
	}
	return computeFromImage(img)
}

// ComputeVideoHash computes pHash for a video using a frame at 10% duration.
func ComputeVideoHash(videoData []byte, durationSeconds float64) (uint64, error) {
	return ComputeVideoHashContext(context.Background(), videoData, durationSeconds)
}

// ComputeVideoHashContext hashes a video frame while observing cancellation.
func ComputeVideoHashContext(ctx context.Context, videoData []byte, durationSeconds float64) (uint64, error) {
	t := durationSeconds * 0.10
	if t < 0.5 {
		t = 0.5
	}
	return computeVideoFrameContext(ctx, videoData, t)
}

// FindBestMatch finds the closest pHash match from a list of existing hashes.
// Returns the index of the best match and the hamming distance.
// If no match is within threshold, returns -1.
func FindBestMatch(newHash uint64, existingHashes []uint64, threshold int) (bestIdx int, bestDist int) {
	bestIdx = -1
	bestDist = 65 // impossible high

	for i, existing := range existingHashes {
		if existing == 0 {
			continue // skip photos without pHash
		}
		dist := HammingDistance(newHash, existing)
		if dist < bestDist {
			bestDist = dist
			bestIdx = i
		}
	}

	if bestDist > threshold {
		return -1, bestDist
	}
	return bestIdx, bestDist
}

func computeFromImage(img image.Image) (uint64, error) {
	hash, err := goimagehash.PerceptionHash(img)
	if err != nil {
		return 0, fmt.Errorf("compute phash: %w", err)
	}
	return hash.GetHash(), nil
}

func decodeViaFFmpeg(ctx context.Context, data []byte, ext string) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	input := "pipe:0"
	var cleanup func()
	if ext != "" {
		tmp, err := os.CreateTemp("", "phash-in-*"+ext)
		if err != nil {
			return nil, fmt.Errorf("ffmpeg temp file: %w", err)
		}
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return nil, fmt.Errorf("ffmpeg temp write: %w", err)
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmp.Name())
			return nil, fmt.Errorf("ffmpeg temp close: %w", err)
		}
		input = tmp.Name()
		cleanup = func() { os.Remove(tmp.Name()) }
	}
	if cleanup != nil {
		defer cleanup()
	}

	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-i", input,
		"-frames:v", "1",
		"-f", "image2pipe",
		"-vcodec", "png",
		"pipe:1",
	)
	cmd.WaitDelay = 5 * time.Second
	if ext == "" {
		cmd.Stdin = bytes.NewReader(data)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("ffmpeg convert: %w: %s", err, stderr.String())
	}
	img, _, err := image.Decode(&out)
	if err != nil {
		return nil, fmt.Errorf("decode ffmpeg output: %w", err)
	}
	return img, nil
}
