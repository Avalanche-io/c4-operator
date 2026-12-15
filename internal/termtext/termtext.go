// Package termtext makes text from someone else safe to print on a
// terminal: what a farm says, a device names itself, or an entry's writer
// chose.
package termtext

import (
	"strings"
	"unicode"
)

// Printable is s with nothing a terminal acts on: no control characters
// (C0, DEL, C1, so no escape sequence), no bidirectional overrides, and at
// most 80 characters.
func Printable(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f:
			continue
		case r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f || r == 0x061c:
			continue
		case unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r):
			continue
		}
		if n == 80 {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
