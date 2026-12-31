//go:build !js

package nodes

import (
	"strings"
	"testing"
)

func TestRLP(t *testing.T) {
	// Examples from the Ethereum RLP specification.
	cases := []struct {
		got  []byte
		want string
	}{
		{rlpBytes([]byte("dog")), "83646f67"},
		{rlpList(rlpBytes([]byte("cat")), rlpBytes([]byte("dog"))), "c88363617483646f67"},
		{rlpBytes(nil), "80"},
		{rlpList(), "c0"},
		{rlpInt(nil), "80"},
		{rlpBytes([]byte{0x0f}), "0f"},
		{rlpBytes([]byte{0x04, 0x00}), "820400"},
		{rlpBytes([]byte(strings.Repeat("a", 56)))[:2], "b838"},
	}
	for i, c := range cases {
		if got := hexOf(c.got); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, x := range b {
		out = append(out, digits[x>>4], digits[x&15])
	}
	return string(out)
}
