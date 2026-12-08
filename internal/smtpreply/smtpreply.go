// Package smtpreply cleans the text of a remote server's SMTP reply so it can
// be carried and stored. The output is the remote server's own wording, never
// trusted: it can echo addresses and message content. Callers show it as plain
// text and never write it to a log, error string, audit row, webhook or the
// Edge journal.
package smtpreply

import (
	"regexp"
	"strings"
)

// MaxBytes is the longest cleaned text. Migration 054 mirrors it in a CHECK.
const MaxBytes = 256

const (
	// maxRaw only bounds the work; the reply is already in memory.
	maxRaw = 4096
	// maxToken is the length of a bounce token with its "b+" prefix, rounded up.
	maxToken = 64
	// ellipsis ends a text that was cut to MaxBytes.
	ellipsis = "..."
	// minWordCut is the earliest byte at which a cut backs up to a space.
	minWordCut = 128
)

var (
	enhancedPrefix = regexp.MustCompile(`^[245]\.\d{1,3}\.\d{1,3}(?:\s|$)`)
	// A bounce token (internal/bounceaddress) attributes a forged bounce to one
	// delivery, and the database keeps only its hash, so it is masked.
	bounceToken       = regexp.MustCompile(`(?i)b\+[0-9a-f]{32}`)
	bounceTokenPrefix = regexp.MustCompile(`(?i)b\+[0-9a-f]{1,31}$`)
)

// Reduce returns the cleaned text, or "" when nothing is left: printable ASCII
// with single spaces, a multi-line reply joined and its repeated enhanced
// status removed, the bounce token masked, and at most MaxBytes bytes. It is
// idempotent.
func Reduce(raw string) string {
	// The token is masked on a window a little past the cut, so one that
	// straddles the cut is masked whole; a partial one left at the cut is
	// masked too.
	if len(raw) > maxRaw+maxToken {
		raw = raw[:maxRaw+maxToken]
	}
	raw = bounceToken.ReplaceAllString(raw, "b+<token>")
	if len(raw) > maxRaw {
		raw = bounceTokenPrefix.ReplaceAllString(raw[:maxRaw], "b+<token>")
	}
	lines := strings.Split(raw, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	// net/textproto removes the "550-" prefixes but leaves a repeated enhanced
	// status at the start of each following line.
	if code := enhancedPrefix.FindString(lines[0]); code != "" {
		code = strings.TrimSpace(code)
		for i := 1; i < len(lines); i++ {
			if rest, ok := strings.CutPrefix(lines[i], code); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\r') {
				lines[i] = rest
			}
		}
	}
	var out strings.Builder
	for _, r := range strings.Join(lines, " ") {
		switch {
		case r == '\t' || r == '\r' || r == '\v' || r == '\f':
			out.WriteByte(' ')
		case r < ' ' || r == 0x7f:
		case r > 0x7e:
			// Non-ASCII and invalid UTF-8 (which ranges as U+FFFD).
			out.WriteByte('?')
		default:
			out.WriteByte(byte(r))
		}
	}
	text := strings.Join(strings.Fields(out.String()), " ")
	text = bounceToken.ReplaceAllString(text, "b+<token>")
	if len(text) > MaxBytes {
		text = text[:MaxBytes-len(ellipsis)]
		if i := strings.LastIndexByte(text, ' '); i >= minWordCut {
			text = text[:i]
		}
		text = strings.TrimSpace(text) + ellipsis
	}
	return text
}

// Valid reports whether text is exactly what Reduce can return and what the
// database CHECK accepts: 1 to MaxBytes bytes of printable ASCII, single spaces
// only between characters.
func Valid(text string) bool {
	if len(text) < 1 || len(text) > MaxBytes {
		return false
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == ' ':
			if i == 0 || i == len(text)-1 || text[i-1] == ' ' {
				return false
			}
		case c < '!' || c > '~':
			return false
		}
	}
	return true
}
