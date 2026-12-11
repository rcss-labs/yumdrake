package assistantproxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxFrameBytes bounds one SSE frame; a bigger one is a protocol error.
const maxFrameBytes = 1 << 20

// ErrFrameTooLarge is returned by Parser.Next for a frame over 1 MiB.
var ErrFrameTooLarge = errors.New("assistantproxy: sse frame too large")

// Parser reads server-sent events from a stream.
type Parser struct {
	r *bufio.Reader
}

// NewParser returns a Parser over r.
func NewParser(r io.Reader) *Parser {
	return &Parser{r: bufio.NewReaderSize(r, 4096)}
}

// Next returns the next event. It returns io.EOF at the end of the stream
// (an unfinished frame at the end is discarded), skips comment lines and
// frames that carry neither an event name nor data.
func (p *Parser) Next() (Event, error) {
	var (
		name    string
		data    [][]byte
		size    int
		hasData bool
	)
	for {
		line, err := p.readLine(maxFrameBytes - size)
		if err != nil {
			return Event{}, err
		}
		size += len(line) + 1
		if len(line) == 0 {
			if name == "" && !hasData {
				continue
			}
			return Event{Name: name, Data: json.RawMessage(bytes.Join(data, []byte("\n")))}, nil
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			name = string(value)
		case "data":
			hasData = true
			data = append(data, append([]byte(nil), value...))
		}
	}
}

// readLine returns one line without its terminator ("\n" or "\r\n"). It fails
// with ErrFrameTooLarge when the line is longer than limit.
func (p *Parser) readLine(limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := p.r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, ErrFrameTooLarge
		}
		switch {
		case err == nil:
			line = bytes.TrimSuffix(line, []byte("\n"))
			return bytes.TrimSuffix(line, []byte("\r")), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return nil, err
		}
	}
}

// WriteEvent writes e as one SSE frame.
func WriteEvent(w io.Writer, e Event) error {
	_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Name, e.Data)
	return err
}

// WriteComment writes an SSE comment, which clients ignore (a keep-alive).
func WriteComment(w io.Writer, text string) error {
	_, err := fmt.Fprintf(w, ": %s\n\n", text)
	return err
}
