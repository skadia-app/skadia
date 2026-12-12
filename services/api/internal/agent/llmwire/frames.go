package llmwire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	maxEvaluationFrame  = 256 << 10
	maxEvaluationOutput = 512 << 10
)

// frameReader counts raw bytes, including comments and separators. ReadSlice
// bounds each increment before any growth of the line or event buffers.
type frameReader struct {
	reader       *bufio.Reader
	evaluation   bool
	total, frame int
}

func (f *frameReader) readLine() ([]byte, error) {
	var line []byte
	for {
		part, err := f.reader.ReadSlice('\n')
		f.total += len(part)
		f.frame += len(part)
		if f.evaluation && (f.frame > maxEvaluationFrame || f.total > maxChatCompletionBodyBytes) {
			return nil, &InterruptedError{Code: "response_too_large"}
		}
		if err != bufio.ErrBufferFull && line == nil {
			return part, err
		}
		line = append(line, part...)
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}

// A standalone JSON body can carry a provider error even when a stream
// was requested. Never accept a non-streaming success as an SSE response.
func (f *frameReader) jsonError(first []byte) ([]byte, error) {
	raw := bytes.Clone(first)
	if !json.Valid(raw) {
		// Read multiline error bodies in linear time. They are bounded
		// independently of any production stream output allowance.
		for len(raw) < maxEvaluationFrame {
			part, err := f.readLine()
			if err != nil && err != io.EOF {
				return nil, err
			}
			raw = append(raw, part...)
			if err == io.EOF {
				break
			}
		}
	}
	if detail, err := providerError(raw); err != nil || detail == nil {
		return nil, errors.New("unexpected JSON stream body")
	}
	return raw, nil
}

func (f *frameReader) next() (string, []byte, error) {
	f.frame = 0
	var name string
	var data []byte
	haveData := false
	for {
		line, err := f.readLine()
		if err != nil && err != io.EOF {
			return "", nil, err
		}
		if err == io.EOF && len(line) == 0 {
			if haveData {
				return name, data, nil
			}
			return "", nil, io.EOF
		}
		if !utf8.Valid(line) {
			return "", nil, errors.New("invalid UTF-8 stream data")
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if haveData {
				return name, data, nil
			}
			f.frame = 0
			name = ""
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		switch string(field) {
		case "", "id", "retry":
			continue
		case "event":
			name = strings.TrimSpace(string(value))
		case "data":
			if haveData {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(value, []byte(" "))...)
			haveData = true
		default:
			if !haveData && bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
				raw, err := f.jsonError(line)
				return "", raw, err
			}
			return "", nil, errors.New("unexpected event stream field")
		}
	}
}
