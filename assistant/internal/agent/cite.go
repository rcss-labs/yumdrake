package agent

import "strings"

const (
	citeOpen         = "[["
	citeClose        = "]]"
	citeMarkerMaxLen = 300
)

// citeParser rewrites [[handle]] markers in streamed text. It holds back text from a "[[" until its "]]", and also any
// trailing spaces, because an unknown marker takes the space before it along. resolve answers the text that replaces a
// known handle; an unknown handle is removed. A marker longer than citeMarkerMaxLen is passed through as plain text.
type citeParser struct {
	resolve func(handle string) (string, bool)
	out     func(text string)
	held    string
}

func newCiteParser(resolve func(handle string) (string, bool), out func(text string)) *citeParser {
	return &citeParser{resolve: resolve, out: out}
}

// Write takes the next piece of model text.
func (p *citeParser) Write(delta string) {
	p.held += delta
	for {
		start := strings.Index(p.held, citeOpen)
		if start < 0 {
			p.releaseSafePrefix()
			return
		}
		end := strings.Index(p.held[start+len(citeOpen):], citeClose)
		if end < 0 {
			if len(p.held)-start > citeMarkerMaxLen {
				p.out(p.held)
				p.held = ""
				return
			}
			p.out(strings.TrimRight(p.held[:start], " "))
			p.held = p.held[len(strings.TrimRight(p.held[:start], " ")):]
			return
		}
		markerEnd := start + len(citeOpen) + end + len(citeClose)
		if markerEnd-start > citeMarkerMaxLen {
			p.out(p.held[:markerEnd])
			p.held = p.held[markerEnd:]
			continue
		}
		before := p.held[:start]
		handle := strings.TrimSpace(p.held[start+len(citeOpen) : markerEnd-len(citeClose)])
		replacement, known := p.resolve(handle)
		if known {
			p.out(before + replacement)
		} else {
			p.out(strings.TrimSuffix(before, " "))
		}
		p.held = p.held[markerEnd:]
	}
}

// releaseSafePrefix emits what cannot be part of a marker: not trailing spaces and not a lone final "[".
func (p *citeParser) releaseSafePrefix() {
	keep := len(p.held)
	if strings.HasSuffix(p.held, "[") {
		keep--
	}
	for keep > 0 && p.held[keep-1] == ' ' {
		keep--
	}
	if keep > 0 {
		p.out(p.held[:keep])
		p.held = p.held[keep:]
	}
}

// Close ends the stream: an unclosed marker is dropped, anything else held back is released.
func (p *citeParser) Close() {
	if start := strings.Index(p.held, citeOpen); start >= 0 {
		p.out(strings.TrimRight(p.held[:start], " "))
	} else {
		p.out(p.held)
	}
	p.held = ""
}
