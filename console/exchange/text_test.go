//go:build !js

package exchange

import (
	"errors"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/nodes"
)

// TestTextChecks: they agree with the patterns they stand for.
func TestTextChecks(t *testing.T) {
	addr := regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	path := regexp.MustCompile(`^/(exchange|x/[a-z0-9_-]{1,32})$`)
	script := regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	code := regexp.MustCompile(`61([0-9a-f]{4})8061([0-9a-f]{4})5f395ff3fe`)
	rnd := rand.New(rand.NewSource(3))
	good := "0x" + strings.Repeat("aF09", 10)
	for i := 0; i < 20_000; i++ {
		b := []byte(good)[:42-rnd.Intn(2)]
		if i > 0 {
			b[rnd.Intn(len(b))] = byte(rnd.Intn(256))
		}
		if basics.IsEVMAddr(string(b)) != addr.MatchString(string(b)) {
			t.Fatalf("%q as an address", b)
		}
		p := []byte("/x/south-2_" + strings.Repeat("a", rnd.Intn(24)))
		if i > 0 {
			p[rnd.Intn(len(p))] = byte(rnd.Intn(256))
		}
		if goodPath(string(p)) != path.MatchString(string(p)) {
			t.Fatalf("%q as a path", p)
		}
		var page strings.Builder
		for n := rnd.Intn(8); n > 0; n-- {
			page.WriteString([]string{"<script>", "</script>", "a\nb", "<script src=x>"}[rnd.Intn(4)])
		}
		got := door.InlineScripts(page.String())
		want := script.FindAllStringSubmatch(page.String(), -1)
		if len(got) != len(want) {
			t.Fatalf("%q: scripts %q, want %q", page.String(), got, want)
		}
		for k := range want {
			if got[k] != want[k][1] {
				t.Fatalf("%q: script %q, want %q", page.String(), got[k], want[k][1])
			}
		}
	}
	for s, want := range map[string]bool{good + "\n": false, "": false, "0x": false, "/exchange": false} {
		if basics.IsEVMAddr(s) != want {
			t.Fatalf("%q", s)
		}
	}
	for s, want := range map[string]bool{"/exchange": true, "/exchange\n": false, "/x/": false, "/x/" + strings.Repeat("a", 33): false, "": false, "/x/A": false} {
		if goodPath(s) != want {
			t.Fatalf("%q", s)
		}
	}
	for _, bin := range []string{nodes.CastleVaultBin, nodes.CastleVaultPQBin, nodes.CastleVaultUSDBin, nodes.CastleVaultOldBin, nodes.CastleVaultPQOldBin} {
		bin = strings.ToLower(strings.TrimSpace(bin))
		m := code.FindStringSubmatch(bin)
		if size, from := nodes.CodeSize(bin); m == nil || size != m[1] || from != m[2] {
			t.Fatalf("the contract's size is read as %q from %q, want %v", size, from, m)
		}
	}
	if s, _ := nodes.CodeSize("6112348061567g5f395ff3fe"); s != "" {
		t.Fatal("that's no contract")
	}

	for said, want := range map[string]string{
		"VM Exception: reverted with reason string 'not yours'":    "Not yours.",
		"execution reverted: too early":                            "Too early.",
		`{"message":"execution reverted: no such vault","code":3}`: "No such vault.",
		"execution reverted: ":                                     "execution reverted: ",
		"reverted with reason string ''":                           "reverted with reason string ''",
		"something else":                                           "something else",
		`execution reverted: \"`:                                   `execution reverted: \"`,
	} {
		if got := nodes.RevertReason(errors.New(said)); got != want {
			t.Fatalf("%q is told as %q, want %q", said, got, want)
		}
	}
}
