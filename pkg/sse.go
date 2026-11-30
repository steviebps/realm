package realm

import (
	"bufio"
	"bytes"
	"io"
)

// readEvents reads server-sent events from r until it ends, calling onEvent
// with each event's name ("message" when it has none), id, and data, and
// received for each line read (so the caller can tell a live stream from a
// dead one). An error from onEvent ends the read and is returned; the end of
// r returns nil. Lines end with "\n", "\r\n", or "\r". The TypeScript SDK's
// readEvents (sdk/typescript/src/sse.ts) reads streams the same way.
func readEvents(r io.Reader, received func(), onEvent func(name, id string, data []byte) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxChamberBytes)
	scanner.Split(scanLines)
	var (
		event   string
		id      string
		data    []byte
		hasData bool
	)
	for scanner.Scan() {
		received()
		line := scanner.Bytes()
		if len(line) == 0 {
			// A blank line dispatches the event.
			if hasData {
				if event == "" {
					event = "message"
				}
				if err := onEvent(event, id, data); err != nil {
					return err
				}
			}
			event, id, data, hasData = "", "", data[:0], false
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			event = string(value)
		case "id":
			id = string(value)
		case "data":
			if hasData {
				data = append(data, '\n')
			}
			data = append(data, value...)
			hasData = true
		}
		// Comments (": ping" heartbeats) and the retry field need nothing.
	}
	return scanner.Err()
}

// scanLines is bufio.ScanLines for server-sent events, whose lines may also
// end with a lone "\r".
func scanLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	// IndexByte, unlike IndexAny, is vectorized: a line may be megabytes.
	i := bytes.IndexByte(data, '\n')
	if cr := bytes.IndexByte(data, '\r'); cr >= 0 && (i < 0 || cr < i) {
		i = cr
	}
	switch {
	case i < 0:
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	case data[i] == '\n':
		return i + 1, data[:i], nil
	case i+1 < len(data):
		if data[i+1] == '\n' {
			return i + 2, data[:i], nil
		}
		return i + 1, data[:i], nil
	case atEOF:
		return i + 1, data[:i], nil
	}
	// a "\r" that may be the first half of a "\r\n"
	return 0, nil, nil
}
