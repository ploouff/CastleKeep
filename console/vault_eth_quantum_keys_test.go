//go:build !js

package main

import (
	"bytes"
	"crypto/rand"
	"testing"
	"time"
)

func randMsg(t *testing.T) []byte {
	m := make([]byte, 32)
	if _, err := rand.Read(m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestPQSignatures: good signatures check out; any change to the message,
// the signature or the key makes them fail.
func TestPQSignatures(t *testing.T) {
	start := time.Now()
	b := newPQBook()
	key := b.Key()
	t.Logf("built a book of %d one-time keys in %v; signature %d bytes", pqPages, time.Since(start).Round(time.Millisecond), pqSigLen)
	other := newPQBook().Key()
	for _, page := range []int{0, 1, 2, 511, 512, pqPages - 1} {
		msg := randMsg(t)
		sig := b.signPage(page, msg)
		if len(sig) != pqSigLen {
			t.Fatalf("signature is %d bytes, want %d", len(sig), pqSigLen)
		}
		if pqPage(sig) != page {
			t.Fatalf("page %d reads back as %d", page, pqPage(sig))
		}
		if !pqVerify(key, msg, sig) {
			t.Fatalf("page %d: a good signature doesn't check out", page)
		}
		if pqVerify(other, msg, sig) {
			t.Fatalf("page %d: checks out against another book's key", page)
		}
		bad := append([]byte{}, msg...)
		bad[31] ^= 1
		if pqVerify(key, bad, sig) {
			t.Fatalf("page %d: checks out for an edited message", page)
		}
		// Change one byte in each part: public seed, page, a chain, the path.
		for _, at := range []int{0, 63, 64, 64 + 32*40 + 5, 64 + pqLen*32, pqSigLen - 1} {
			s := append([]byte{}, sig...)
			s[at] ^= 0x10
			if pqVerify(key, msg, s) {
				t.Fatalf("page %d: an edited signature (byte %d) checks out", page, at)
			}
		}
		if pqVerify(key, msg, sig[:pqSigLen-1]) || pqVerify(key, msg, append(append([]byte{}, sig...), 0)) {
			t.Fatalf("page %d: a signature of the wrong length checks out", page)
		}
	}
	// The same book rebuilt from its seed gives the same key and signatures.
	c := pqBookFrom(b.seed, 0)
	msg := randMsg(t)
	if !bytes.Equal(c.Key(), key) || !bytes.Equal(c.signPage(7, msg), b.signPage(7, msg)) {
		t.Fatal("a book rebuilt from its seed differs")
	}
}

// TestPQDigits: the checksum goes down whenever a message digit goes up, so
// hashing further along a chain can't turn a signature into one for another
// message.
func TestPQDigits(t *testing.T) {
	zero := pqDigits(make([]byte, 32))
	if zero[64] != 960>>8 || zero[65] != (960>>4)&15 || zero[66] != 960&15 {
		t.Fatalf("checksum of all zeros: %v", zero[64:])
	}
	ff := bytes.Repeat([]byte{0xff}, 32)
	if d := pqDigits(ff); d[64]+d[65]+d[66] != 0 || d[0] != 15 || d[63] != 15 {
		t.Fatalf("digits of all ones: %v", d)
	}
	m := randMsg(t)
	d := pqDigits(m)
	if d[0] != int(m[0]>>4) || d[1] != int(m[0]&15) || d[63] != int(m[31]&15) {
		t.Fatal("digits are in the wrong order")
	}
}
