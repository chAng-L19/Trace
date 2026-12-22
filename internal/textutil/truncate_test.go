package textutil

import (
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		limit      int
		want       string
	}{
		{"empty", "", 0, ""},
		{"zero", "abc", 0, ""},
		{"ascii", "abc", 2, "ab"},
		{"complete", "中文", 6, "中文"},
		{"short multibyte", "中文", 2, ""},
		{"multibyte boundary", "中文", 3, "中"},
		{"inside second rune", "中文", 5, "中"},
		{"inside emoji", "a😀b", 4, "a"},
		{"emoji boundary", "a😀b", 5, "a😀"},
		{"larger than input", "a😀b", 20, "a😀b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := TruncateUTF8(tt.text, tt.limit)
			if got != tt.want || len(got) > tt.limit || !utf8.ValidString(got) {
				t.Fatalf("TruncateUTF8(%q, %d) = %q; want %q", tt.text, tt.limit, got, tt.want)
			}
		})
	}
}
