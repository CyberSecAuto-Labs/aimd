package output

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"

	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// ownEscapes matches the color codes Colorize emits, the only terminal escapes
// aimd prints on purpose.
var ownEscapes = regexp.MustCompile(`\x1b\[(?:0|31|32|33)m`)

// SafeWriter cleans everything aimd prints. Project names, machine names, paths
// and git output can come from another machine through the synced store, so
// terminal control sequences are neutralised and URL credentials removed.
type SafeWriter struct{ w io.Writer }

// NewSafeWriter wraps w.
func NewSafeWriter(w io.Writer) *SafeWriter { return &SafeWriter{w: w} }

// Unwrap returns the underlying writer so color detection can see the terminal.
func (s *SafeWriter) Unwrap() io.Writer { return s.w }

// Write implements io.Writer. It reports the length of p on success because the
// cleaned text may be shorter than the input.
func (s *SafeWriter) Write(p []byte) (int, error) {
	text := redact.Text(string(p))
	var sb strings.Builder
	last := 0
	for _, m := range ownEscapes.FindAllStringIndex(text, -1) {
		sb.WriteString(clean(text[last:m[0]], "\n\t"))
		sb.WriteString(text[m[0]:m[1]])
		last = m[1]
	}
	sb.WriteString(clean(text[last:], "\n\t"))
	if _, err := io.WriteString(s.w, sb.String()); err != nil {
		return 0, fmt.Errorf("writing output: %w", err)
	}
	return len(p), nil
}

// Line makes a stored value safe to print inside one line of output. Unlike
// SafeWriter it also replaces line breaks, so a value cannot forge a new line.
func Line(s string) string { return clean(s, "") }

// clean replaces control characters, except those in keep, and the invisible
// characters that reorder text. Invalid UTF-8 becomes the replacement character.
func clean(s, keep string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune(keep, r):
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return '?'
		default:
			return r
		}
	}, s)
}
