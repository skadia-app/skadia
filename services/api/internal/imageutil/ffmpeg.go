package imageutil

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

// GenerateThumbnailFFmpeg is GenerateThumbnailFFmpegContext without a context.
func GenerateThumbnailFFmpeg(inputBytes []byte, ext string, maxSize int, offsetS float64) ([]byte, error) {
	return GenerateThumbnailFFmpegContext(context.Background(), inputBytes, ext, maxSize, offsetS)
}

// GenerateThumbnailFFmpegContext returns a JPEG of a video frame, or of an image
// in a format that image.Decode does not know, such as HEIC or JXL. It is
// upright, fits within maxSize on both edges and is never enlarged.
//
// ext is the file extension with the dot, which tells ffmpeg the format.
// offsetS is the position of the frame in seconds, 0 for the first one.
func GenerateThumbnailFFmpegContext(ctx context.Context, inputBytes []byte, ext string, maxSize int, offsetS float64) ([]byte, error) {
	return runFFmpegThumbnail(ctx, inputBytes, ext, scaleFilter(maxSize), offsetS)
}

// stillImageFFmpeg is GenerateThumbnailFFmpegContext for images. It puts
// transparent areas on white, which JPEG would turn black.
func stillImageFFmpeg(ctx context.Context, inputBytes []byte, ext string, maxSize int) ([]byte, error) {
	filter := scaleFilter(maxSize) + ",format=rgba,split[image][copy];" +
		"[copy]drawbox=color=white:replace=1:thickness=fill[white];" +
		"[white][image]overlay=format=auto,format=yuvj420p"
	return runFFmpegThumbnail(ctx, inputBytes, ext, filter, 0)
}

// scaleFilter never enlarges. ffmpeg has already turned the frame upright.
func scaleFilter(maxSize int) string {
	return fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", maxSize, maxSize)
}

func runFFmpegThumbnail(ctx context.Context, inputBytes []byte, ext, filter string, offsetS float64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Temporäre Eingabedatei anlegen
	tmp, err := os.CreateTemp("", "ffmpeg-in-*"+ext)
	if err != nil {
		return nil, fmt.Errorf("ffmpeg temp file: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(inputBytes); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("ffmpeg temp write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("ffmpeg temp close: %w", err)
	}

	// -ss vor -i (Input Seeking) ist schneller als Output Seeking für Videos.
	args := []string{"-y"}
	if offsetS > 0 {
		args = append(args, "-ss", strconv.FormatFloat(offsetS, 'f', 3, 64))
	}
	args = append(args,
		"-i", tmp.Name(),
		"-vframes", "1",
		"-vf", filter,
		"-f", "image2",
		"-vcodec", "mjpeg",
		"pipe:1",
	)
	cmd := extproc.Command(ctx, "ffmpeg", args...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("ffmpeg exec: %w (stderr: %s)", err, stderr.String())
	}

	if stdout.Len() == 0 {
		return nil, fmt.Errorf("ffmpeg produced no output (stderr: %s)", stderr.String())
	}

	return stdout.Bytes(), nil
}
