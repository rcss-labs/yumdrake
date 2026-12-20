package turn

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
)

// maxHeldBytes bounds how far back a possible placeholder start is looked for.
const maxHeldBytes = 40

// placeholderStart matches every prefix of a placeholder, with or without its digits.
var placeholderStart = regexp.MustCompile(`^(?:h|ho|hos|host|host-\d*|i|ip|ip-\d*|a|ac|acc|acct|acct-\d*|m|ma|mai|mail|mail-\d*)$`)

// Restorer puts real values back into a stream of text deltas. A placeholder may arrive split across deltas, so a
// trailing fragment that could be the start of one is held back until the next delta or Flush decides.
type Restorer struct {
	redactor redact.Redactor
	held     string
	prev     string // last character already emitted, so a placeholder glued to it is not restored
}

// NewRestorer returns a restorer for r's placeholders.
func NewRestorer(r redact.Redactor) *Restorer { return &Restorer{redactor: r} }

// Push returns the text of delta that is safe to send now, restored.
func (r *Restorer) Push(delta string) string {
	buf := r.held + delta
	cut := len(buf)
	for i := max(0, len(buf)-maxHeldBytes); i < len(buf); i++ {
		if !placeholderStart.MatchString(buf[i:]) {
			continue
		}
		cut = i
		break
	}
	r.held = buf[cut:]
	return r.emit(buf[:cut])
}

// Flush returns what is still held back, as it is.
func (r *Restorer) Flush() string {
	rest := r.held
	r.held = ""
	return r.emit(rest)
}

func (r *Restorer) emit(text string) string {
	if text == "" {
		return ""
	}
	// The previous character is put in front so a placeholder glued to it is seen as glued and not restored. Restore
	// leaves that prefix as it is (a placeholder is at least four ASCII characters), so it is cut off by its length.
	out := strings.TrimPrefix(r.redactor.Restore(r.prev+text), r.prev)
	_, size := utf8.DecodeLastRuneInString(text)
	r.prev = text[len(text)-size:]
	return out
}
