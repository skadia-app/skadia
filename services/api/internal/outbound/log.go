package outbound

import (
	"bytes"
	"io"
)

// LogWriter passes lines of the log package on to w. It cuts one of the HTTP
// client that quotes what a server sent beyond its response: a server may repeat
// the request there, and the client offers no other way to keep it out of the
// log.
func LogWriter(w io.Writer) io.Writer { return logWriter{w} }

type logWriter struct{ io.Writer }

var unsolicitedResponse = []byte("Unsolicited response received on idle HTTP channel")

func (w logWriter) Write(line []byte) (int, error) {
	if start := bytes.Index(line, unsolicitedResponse); start >= 0 {
		cut := append(bytes.Clone(line[:start+len(unsolicitedResponse)]), '\n')
		if _, err := w.Writer.Write(cut); err != nil {
			return 0, err
		}
		return len(line), nil
	}
	return w.Writer.Write(line)
}
