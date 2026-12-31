//go:build !js

package wallet

import (
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

func TestShortText(t *testing.T) {
	for in, want := range map[string]string{
		"Pizza": "Pizza", "  two\nlines\t": "two lines", "a\x00b\x1b[31mc": "ab[31mc", "\u202eevil\u2066": "evil",
		"zero\u200bwidth": "zerowidth", "": "", "\xff\xfeok": "ok", "ça fait 😀": "ça fait 😀",
		strings.Repeat("é", 200): strings.Repeat("é", talk.PayTextMost),
	} {
		if got := basics.ShortText(in, talk.PayTextMost); got != want {
			t.Errorf("%q became %q", in, got)
		}
	}
	for a, b := range map[string]bool{"K7QM-2XRD-9TFB": true, "k7qm2xrd9tfb": true, " K7QM 2XRD 9TFB ": true, "K7QM-2XRD-9TFC": false, "": false} {
		if sameCode(a, "K7QM-2XRD-9TFB") != b {
			t.Errorf("code %q", a)
		}
	}
}
