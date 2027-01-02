package agentimport

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/profile/untyped/fieldnum"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// maxProlog is how much can come before the first element of an XML file.
const maxProlog = 64 << 10

// detectFormat returns "fit", "gpx" or "tcx", or nothing for other content. In XML
// the first element decides, whatever its prefix or a comment before it says.
func detectFormat(content []byte) string {
	if !bytes.HasPrefix(content, []byte("<")) && importutil.DetectFormat(content, "") == "fit" {
		return "fit"
	}
	d := xml.NewDecoder(io.LimitReader(bytes.NewReader(content), maxProlog))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	for {
		token, err := d.Token()
		if err != nil {
			return ""
		}
		switch t := token.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(bytes.TrimPrefix(t, []byte("\xef\xbb\xbf")))) > 0 {
				return ""
			}
		case xml.StartElement:
			return map[string]string{"gpx": "gpx", "TrainingCenterDatabase": "tcx"}[t.Name.Local]
		}
	}
}

// holdsTooMuch reports whether a file has more points than a recording may have. A
// parser holds all of them in memory at once, so this comes before it.
func holdsTooMuch(format string, content []byte) bool {
	switch format {
	case "gpx":
		return countElements(content, "trkpt", MaxRecordingPoints+1) > MaxRecordingPoints
	case "tcx":
		return countElements(content, "Trackpoint", MaxRecordingPoints+1) > MaxRecordingPoints
	}
	return fitHoldsTooMuch(content)
}

// fitMessages says what the messages of a local type are.
type fitMessages struct {
	number typedef.MesgNum
	start  int // where the start of a session stands in its message, 0 if nowhere
}

func readFITDefinition(b []byte) fitMessages {
	number := uint16(b[3]) | uint16(b[4])<<8
	if b[2] == 1 { // big-endian
		number = uint16(b[3])<<8 | uint16(b[4])
	}
	m := fitMessages{number: typedef.MesgNum(number)}
	at := 1
	for i := range int(b[5]) {
		field, size := b[6+3*i], int(b[7+3*i])
		if m.number == typedef.MesgNumSession && field == fieldnum.SessionStartTime && size == 4 {
			m.start = at
		}
		at += size
	}
	return m
}

// fitHoldsTooMuch counts the points of a FIT file for each session that begins at
// the same time, because the parser gives all of them to each of these. It also
// bounds the other messages, which are smaller.
func fitHoldsTooMuch(content []byte) bool {
	var (
		types       [16]fitMessages
		starts      = map[[4]byte]int{}
		points, all int
		shared      = 1
		tooMuch     = errors.New("too many messages")
	)
	_, err := decoder.NewRaw().Decode(bytes.NewReader(content), func(flag decoder.RawFlag, b []byte) error {
		switch flag {
		case decoder.RawFlagMesgDef:
			types[b[0]&0x0f] = readFITDefinition(b)
		case decoder.RawFlagMesgData:
			local := b[0] & 0x0f
			if b[0]&0x80 != 0 { // with a compressed time
				local = b[0] >> 5 & 0x03
			}
			all++
			switch m := types[local]; {
			case m.number == typedef.MesgNumRecord:
				points++
			case m.start > 0:
				start := [4]byte(b[m.start : m.start+4])
				starts[start]++
				shared = max(shared, starts[start])
			}
			if points*shared > MaxRecordingPoints || all > 10*MaxRecordingPoints {
				return tooMuch
			}
		}
		return nil
	})
	return errors.Is(err, tooMuch) // the parser judges any other error
}

// countElements counts the XML elements with a name, up to most.
func countElements(content []byte, name string, most int) (n int) {
	for n < most {
		_, rest, _ := bytes.Cut(content, []byte("<"))
		end := bytes.IndexAny(rest, " \t\r\n/>") // 0 for a closing tag
		if end < 0 {
			break
		}
		if tag := rest[:end]; string(tag[bytes.IndexByte(tag, ':')+1:]) == name {
			n++
		}
		content = rest[end:]
	}
	return n
}
