// Package sanitize makes text from the guest safe to print and store. A
// sample may control the guest, agent included, so control characters
// (terminal escapes: C0, DEL and C1) are replaced and the length is capped.
package sanitize

import "strings"

// Line returns s with every control character replaced by '?', cut to
// limit bytes.
func Line(s string, limit int) string { return clean(s, limit, false) }

// Text is Line, but keeps newlines and tabs.
func Text(s string, limit int) string { return clean(s, limit, true) }

func clean(s string, limit int, keepLines bool) string {
	if len(s) > limit {
		s = s[:limit] + "…"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case keepLines && (r == '\n' || r == '\t'):
			return r
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0:
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}
