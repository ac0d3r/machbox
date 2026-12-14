package sanitize

import (
	"strings"
	"testing"
)

func TestLine(t *testing.T) {
	const limit = 12
	tests := []struct{ in, want string }{
		{"macOS", "macOS"},
		{"15.1 (24B83)", "15.1 (24B83)"},
		{"x\x1b]0;pwn\x07y", "x?]0;pwn?y"},
		{"a\nb\tc\x7f", "a?b?c?"},
		{"c1\u009bm", "c1?m"},
		{"bad\xffutf8", "bad?utf8"},
		{strings.Repeat("a", limit+10), strings.Repeat("a", limit) + "…"},
	}
	for _, tt := range tests {
		if got := Line(tt.in, limit); got != tt.want {
			t.Errorf("Line(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestText(t *testing.T) {
	if got := Text("ok\tline\n\x1b]52;c;evil\x07\x9b31m", 256); got != "ok\tline\n?]52;c;evil??31m" {
		t.Errorf("Text = %q", got)
	}
	long := Text(strings.Repeat("é", 100), 64)
	if !strings.HasSuffix(long, "…") || len(long) > 64+len("…") {
		t.Errorf("long text not capped: %d bytes", len(long))
	}
}
