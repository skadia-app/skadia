// Package phash provides perceptual image hashing for photo duplicate detection.
// Uses DCT-based 64-bit PerceptionHash from goimagehash.
// Threshold: ≤3 bits Hamming distance = duplicate (configurable per user).
package phash

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math/bits"
	"os"

	"github.com/corona10/goimagehash"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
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
	return imageutil.ApplyEXIFOrientation(img, imageutil.ReadEXIFOrientation(data, format)), nil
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
	cmd := extproc.Command(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-ss", fmt.Sprintf("%.2f", atSeconds),
		"-i", "pipe:0",
		"-frames:v", "1",
		"-f", "image2pipe",
		"-vcodec", "png",
		"pipe:1",
	)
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

	cmd := extproc.Command(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-i", input,
		"-frames:v", "1",
		"-f", "image2pipe",
		"-vcodec", "png",
		"pipe:1",
	)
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
