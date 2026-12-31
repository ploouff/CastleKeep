//go:build !js

package wallet

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestQR checks the QR code maker against values from the standard's
// worked examples, and that what it draws reads back.
func TestQR(t *testing.T) {
	// "HELLO WORLD" as version 1-M: its data codewords and their error correction.
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	if got := rsRemainder(data, rsDivisor(10)); !bytes.Equal(got, []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}) {
		t.Fatalf("error correction: %v", got)
	}
	// Format words for level M, masks 0-7.
	want := []int{0b101010000010010, 0b101000100100101, 0b101111001111100, 0b101101101001011,
		0b100010111111001, 0b100000011001110, 0b100111110010111, 0b100101010100000}
	for m, w := range want {
		if got := qrFormatBits(m); got != w {
			t.Fatalf("format word for mask %d: %015b, want %015b", m, got, w)
		}
	}
	// Version 7's version word.
	q := newQR(7)
	var bits int
	for i := 0; i < 18; i++ {
		if q.dark[i/3][q.size-11+i%3] {
			bits |= 1 << i
		}
	}
	if bits != 0b000111110010010100 {
		t.Fatalf("version 7 word: %018b", bits)
	}
	// Sizes, and every code reads back (qrRead below).
	for _, n := range []int{1, 14, 15, 60, 100, 130, 152, 153, 180, 181, 213} {
		msg := bytes.Repeat([]byte("otpauth://"), 30)[:n]
		c, err := qrEncode(msg)
		if err != nil {
			t.Fatalf("%d bytes: %v", n, err)
		}
		got, err := qrRead(c)
		if err != nil || !bytes.Equal(got, msg) {
			t.Fatalf("%d bytes (size %d): read back %q, %v", n, c.size, got, err)
		}
	}
	if _, err := qrEncode(make([]byte, 214)); err == nil {
		t.Fatal("214 bytes didn't fail")
	}
	c, _ := qrEncode([]byte("otpauth://totp/Castlekeep:sam?secret=ABC&issuer=Castlekeep"))
	if s := c.svg("a code"); !strings.HasPrefix(s, "<svg") || !strings.Contains(s, `fill="#fff"`) {
		t.Fatalf("svg: %.80s", s)
	}
}

// qrRead reads a code back the way a scanner does: the format word, the
// mask, the codewords, the error correction, then the bytes.
func qrRead(c *qrCode) ([]byte, error) {
	n := c.size
	ver := (n - 17) / 4
	var f int
	for i := 0; i <= 5; i++ {
		if c.dark[i][8] {
			f |= 1 << i
		}
	}
	for i, p := range [][2]int{{8, 7}, {8, 8}, {7, 8}} {
		if c.dark[p[1]][p[0]] {
			f |= 1 << (6 + i)
		}
	}
	for i := 9; i < 15; i++ {
		if c.dark[8][14-i] {
			f |= 1 << i
		}
	}
	mask := -1
	for m := 0; m < 8; m++ {
		if qrFormatBits(m) == f {
			mask = m
		}
	}
	if mask < 0 {
		return nil, errShort("no format word")
	}
	q := newQR(ver)
	q.dark = make([][]bool, n)
	for y := range q.dark {
		q.dark[y] = append([]bool(nil), c.dark[y]...)
	}
	q.mask(mask)
	var words []byte
	var cur byte
	k := 0
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			for j := 0; j < 2; j++ {
				x, y := right-j, vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if q.fn[y][x] {
					continue
				}
				cur = cur<<1 | map[bool]byte{true: 1}[q.dark[y][x]]
				if k++; k%8 == 0 {
					words = append(words, cur)
				}
			}
		}
	}
	v := qrVersions[ver]
	nb := len(v.blocks)
	blocks := make([][]byte, nb)
	i := 0
	for r := 0; r < v.blocks[nb-1]; r++ {
		for b := 0; b < nb; b++ {
			if r < v.blocks[b] {
				blocks[b] = append(blocks[b], words[i])
				i++
			}
		}
	}
	div := rsDivisor(v.ec)
	var all []byte
	for b := 0; b < nb; b++ {
		ecc := words[i+b : len(words) : len(words)]
		var mine []byte
		for r := 0; r < v.ec; r++ {
			mine = append(mine, ecc[r*nb])
		}
		if !bytes.Equal(rsRemainder(blocks[b], div), mine) {
			return nil, errShort("error correction doesn't match")
		}
		all = append(all, blocks[b]...)
	}
	bit := 0
	read := func(nbits int) int {
		v := 0
		for j := 0; j < nbits; j++ {
			v = v<<1 | int(all[bit>>3]>>(7-bit&7)&1)
			bit++
		}
		return v
	}
	if read(4) != 0b0100 {
		return nil, errShort("not byte mode")
	}
	cb := 8
	if ver >= 10 {
		cb = 16
	}
	out := make([]byte, read(cb))
	for j := range out {
		out[j] = byte(read(8))
	}
	return out, nil
}

type errShort string

func (e errShort) Error() string { return string(e) }

// The page's own QR codes, of addresses to receive at (the extension's small
// window): only what an address looks like, and never a way to put HTML in.
func TestQRAddress(t *testing.T) {
	ask := func(text string) (int, string) {
		r := httptest.NewRequest("GET", "/api/qr?"+url.Values{"text": {text}}.Encode(), nil)
		rec := httptest.NewRecorder()
		QRAPI(rec, r)
		return rec.Code, rec.Body.String()
	}
	for _, a := range []string{"tb1qw508d6qejxtdg4y5r3zarvary0c5xw7kxpjzsx", "0x52908400098527886E0F7030069857D2E4169EE7", "4Nd1mYw9oY3bXrS7o4dXq9PZ6wq6g3v7wT8tq2o1aBcD",
		"https://castlekeep.duckdns.org/#/pay?to=plouf&coin=eth&amount=0.01&for=Pizza&code=K7QM-2XRD-9TFB"} {
		var v struct{ SVG string }
		code, body := ask(a)
		if err := json.Unmarshal([]byte(body), &v); code != 200 || err != nil || !strings.HasPrefix(v.SVG, "<svg") {
			t.Fatalf("%s: %d %s", a, code, body)
		}
	}
	for _, a := range []string{"", "<b>x</b>", "a b", "\"onload=x", strings.Repeat("a", 500),
		"https://castlekeep.duckdns.org/#/pay?to=" + strings.Repeat("a", 300), "https://x/#/pay?to=<b> x", "https://x/#/wallet", "x/#/pay?to=a"} {
		if code, body := ask(a); code == 200 {
			t.Fatalf("%q got a code: %s", a, body)
		}
	}
}
