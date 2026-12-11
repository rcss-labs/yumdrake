package assistantproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// splitReader hands out at most two chunks: the first n bytes, then the rest.
type splitReader struct {
	data []byte
	n    int
	pos  int
}

func (s *splitReader) Read(p []byte) (int, error) {
	if s.pos >= len(s.data) {
		return 0, io.EOF
	}
	end := len(s.data)
	if s.pos < s.n {
		end = s.n
	}
	n := copy(p, s.data[s.pos:end])
	s.pos += n
	return n, nil
}

const fixture = "event: meta\ndata: {\"a\":1}\n\n" +
	": a comment\n\n" +
	"event: text\ndata: {\"t\":\ndata: \"x\"}\n\n" +
	"event: done\ndata: {\"reason\":\"stop\"}\n\n"

func TestParserAtEveryByteBoundary(t *testing.T) {
	for split := 0; split <= len(fixture); split++ {
		p := NewParser(&splitReader{data: []byte(fixture), n: split})
		var names []string
		var datas []string
		for {
			e, err := p.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("split %d: %v", split, err)
			}
			names = append(names, e.Name)
			datas = append(datas, string(e.Data))
		}
		if strings.Join(names, ",") != "meta,text,done" {
			t.Fatalf("split %d: names %v", split, names)
		}
		if datas[0] != `{"a":1}` || datas[1] != "{\"t\":\n\"x\"}" || datas[2] != `{"reason":"stop"}` {
			t.Fatalf("split %d: datas %q", split, datas)
		}
	}
}

func TestParserHandlesCRLF(t *testing.T) {
	p := NewParser(strings.NewReader("event: text\r\ndata: {}\r\n\r\n"))
	e, err := p.Next()
	if err != nil || e.Name != "text" || string(e.Data) != "{}" {
		t.Fatalf("got %+v, %v", e, err)
	}
}

func TestParserFrameOverOneMiBIsAnError(t *testing.T) {
	big := "event: text\ndata: " + strings.Repeat("x", 1<<20+10) + "\n\n"
	p := NewParser(strings.NewReader(big))
	if _, err := p.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("want a frame-size error, got %v", err)
	}
}

func TestWriteThenParseRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Event{Name: EventText, Data: json.RawMessage(`{"delta":"hi"}`)}
	if err := WriteEvent(&buf, in); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "event: text\ndata: {\"delta\":\"hi\"}\n\n" {
		t.Fatalf("frame %q", buf.String())
	}
	if err := WriteComment(&buf, "keep-alive"); err != nil {
		t.Fatal(err)
	}
	p := NewParser(&buf)
	out, err := p.Next()
	if err != nil || out.Name != in.Name || string(out.Data) != string(in.Data) {
		t.Fatalf("got %+v, %v", out, err)
	}
	if _, err := p.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}
