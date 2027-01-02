package httputil

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"
)

// MaxUploadTime is the longest an upload may take in total. The largest file
// Skadia accepts has 4 GiB and needs 9.5 hours at 1 Mbit/s. The bundled proxy
// has a limit of its own, which must not be shorter (docker-compose.yml).
const MaxUploadTime = 12 * time.Hour

// uploadLimits say how slow an upload may be. Each time minBytes have arrived,
// the client gets the time stall again to send the next ones.
type uploadLimits struct {
	stall    time.Duration
	minBytes int64
	total    time.Duration
}

// A phone in a dead spot has a minute to come back. About 1 KiB/s is slower
// than any line on which an upload makes sense. A client that only sends single
// bytes stays below it and is cut off after a minute.
var defaultUploadLimits = uploadLimits{stall: time.Minute, minBytes: 64 << 10, total: MaxUploadTime}

// ErrUploadStalled is the read error of an upload that stopped or stayed below
// the least speed. Answer it with WriteUploadStalled.
var ErrUploadStalled = errors.New("upload stalled")

// UploadStalledCode is the machine-readable code of a stalled upload.
const UploadStalledCode = "upload_stalled"

// AcceptUpload lets the body of r take as long as the line of the client
// needs. Without it, http.Server.ReadTimeout ends every request whose body has
// not arrived in time, however steadily it comes in. Each handler that takes a
// file calls it before it reads the body. The time for the answer
// (http.Server.WriteTimeout) starts again with each read, so that a long
// upload does not use it up.
//
// What the handler does with the data in between does not count as a stall. It
// does count towards MaxUploadTime.
func AcceptUpload(w http.ResponseWriter, r *http.Request) {
	acceptUpload(w, r, defaultUploadLimits)
}

// AcceptUploadWithin applies the same progress deadlines to a shorter transfer.
func AcceptUploadWithin(w http.ResponseWriter, r *http.Request, total time.Duration) {
	limits := defaultUploadLimits
	limits.total = min(limits.total, total)
	acceptUpload(w, r, limits)
}

func acceptUpload(w http.ResponseWriter, r *http.Request, limits uploadLimits) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	body := &uploadBody{
		ReadCloser: r.Body,
		conn:       http.NewResponseController(w),
		limits:     limits,
		end:        time.Now().Add(limits.total),
		perStream:  r.ProtoMajor >= 2,
	}
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok {
		body.answerTime = srv.WriteTimeout
	}
	if err := body.conn.SetReadDeadline(time.Now().Add(limits.stall)); err != nil {
		slog.Warn("extend upload time failed", "error", err)
	}
	body.rest()
	r.Body = body
}

// UploadStalledStatus is not 408: browsers may send the whole request again
// without asking when they get that on a connection they used before.
const UploadStalledStatus = http.StatusBadRequest

// WriteUploadStalled answers a stalled upload and reports whether err is one.
func WriteUploadStalled(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, ErrUploadStalled) {
		return false
	}
	WriteProblem(w, UploadStalledStatus, "Upload stalled",
		"The upload stopped or was too slow. Please try again.", UploadStalledCode, r.URL.Path)
	return true
}

type uploadBody struct {
	io.ReadCloser
	conn       *http.ResponseController
	limits     uploadLimits
	end        time.Time     // of the whole upload
	answerTime time.Duration // zero if the server does not limit it
	perStream  bool
	waited     time.Duration // since minBytes last arrived
	received   int64         // since then
	err        error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	// After the end of an HTTP/1 body the server itself waits on the
	// connection to notice a client that leaves. A deadline set now would look
	// like that and cancel the request.
	if b.err != nil {
		return 0, b.err
	}
	start := time.Now()
	deadline := start.Add(b.limits.stall - b.waited)
	if deadline.After(b.end) {
		deadline = b.end
	}
	if !deadline.After(start) {
		b.err = ErrUploadStalled
		return 0, b.err
	}
	// AcceptUpload has reported a connection without deadlines.
	_ = b.conn.SetReadDeadline(deadline)
	if b.answerTime > 0 {
		_ = b.conn.SetWriteDeadline(deadline.Add(b.answerTime))
	}

	n, err := b.ReadCloser.Read(p)

	b.waited += time.Since(start)
	b.received += int64(n)
	if b.received >= b.limits.minBytes {
		b.waited, b.received = 0, 0
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		err = ErrUploadStalled
	}
	b.err = err
	b.rest()
	return n, err
}

// rest suspends the deadline while nobody reads. An HTTP/2 stream breaks when
// it passes, even if the handler is only busy with the data it has. An HTTP/1
// connection does not notice before the next read. There the deadline stays,
// because it also limits how long the server waits for the rest of a body
// that the handler did not want.
func (b *uploadBody) rest() {
	if b.perStream {
		_ = b.conn.SetReadDeadline(time.Time{})
	}
}
