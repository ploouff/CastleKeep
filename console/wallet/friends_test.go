//go:build !js

package wallet

import (
	"strings"
	"testing"

	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

// TestFriendCard: what counts as a username, and that a card says who it's
// for and can't be changed.
func TestFriendCard(t *testing.T) {
	for text, want := range map[string]string{
		"plouf": "plouf", " @Plouf ": "Plouf", "@0xabc": "0xabc", "@bc1me": "bc1me", "a_b-9": "a_b-9", "@no such": "no such",
		"0xabc": "", "tb1qshort": "", "bcrt1xyz": "", "RLTC1ABC": "", "ab": "", "": "", "has space": "",
		"0x1111111111111111111111111111111111111111":  "",
		"4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM": "",
		"mipcBbFg9gMiCh81Kj8tqqdgoZub1ZJRfn":          "",
		"tb1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq":  "",
		"plouf.": "",
	} {
		if got, is := friendName(text); got != want || is != (want != "") {
			t.Errorf("%q read as %q, %v", text, got, is)
		}
	}
	k, _ := btcec.NewPrivateKey()
	card := func() *talk.PayCard {
		c := &talk.PayCard{User: "Plouf", Addrs: map[string]string{"btc": "tb1qabc", "eth": "0x12"}, At: 5}
		if err := rules.SignCard(c, k); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := rules.CheckCard(card(), "ploUF"); err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(c *talk.PayCard){
		"another name":        func(c *talk.PayCard) { c.User = "mallory" },
		"another address":     func(c *talk.PayCard) { c.Addrs["btc"] = "tb1qevil" },
		"an address more":     func(c *talk.PayCard) { c.Addrs["ltc"] = "tltc1" },
		"an address less":     func(c *talk.PayCard) { delete(c.Addrs, "eth") },
		"another time":        func(c *talk.PayCard) { c.At++ },
		"no signature":        func(c *talk.PayCard) { c.Sig = "" },
		"no addresses":        func(c *talk.PayCard) { c.Addrs = nil; rules.SignCard(c, k) },
		"a line in a line":    func(c *talk.PayCard) { c.Addrs["btc"] = "a\neth=b"; rules.SignCard(c, k) },
		"a line in a coin":    func(c *talk.PayCard) { c.Addrs["btc=a\neth"] = "b"; rules.SignCard(c, k) },
		"too long":            func(c *talk.PayCard) { c.Addrs["btc"] = strings.Repeat("a", 101); rules.SignCard(c, k) },
		"the key in capitals": func(c *talk.PayCard) { rules.SignCard(c, k); c.Key = strings.ToUpper(c.Key) },
		"another key": func(c *talk.PayCard) {
			k2, _ := btcec.NewPrivateKey()
			o := *c
			rules.SignCard(&o, k2)
			c.Key = o.Key
		},
	} {
		c := card()
		change(c)
		if rules.CheckCard(c, "plouf") == nil {
			t.Errorf("a card with %s was taken", what)
		}
	}
	if rules.CheckCard(card(), "mallory") == nil {
		t.Error("a card for somebody else was taken")
	}
	a, b := checkCode(card().Key), checkCode(strings.Repeat("0", 64))
	if len(a) != 14 || a == b || a != checkCode(card().Key) {
		t.Fatalf("check codes %s, %s", a, b)
	}
}
