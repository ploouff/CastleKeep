//go:build !js

package store

// Password-protected save files (store/save_password.go).

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSealRoundTrip(t *testing.T) {
	k, err := NewSealKey([]byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"secret":"abc"}`)
	sealed, err := k.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("abc")) {
		t.Fatal("the sealed file shows the plain text")
	}
	sf, ok := AsSealed(sealed)
	if !ok {
		t.Fatal("not recognised as sealed")
	}
	got, k2, err := Unseal(sf, []byte("correct horse"))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("right password: %v %q", err, got)
	}
	if !bytes.Equal(k2.Key, k.Key) {
		t.Fatal("the key for later saves differs")
	}
	if _, _, err := Unseal(sf, []byte("wrong horse")); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	sf.Data[0] ^= 1
	if _, _, err := Unseal(sf, []byte("correct horse")); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("damaged file: %v", err)
	}
	if _, ok := AsSealed(plain); ok {
		t.Fatal("a plain file was taken for a sealed one")
	}
}

// TestPasswordForAtStart: the start-up rules, with CASTLEKEEP_PASSWORD
// standing in for the keyboard.
func TestPasswordForAtStart(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "wallet-bob.json")
	plain := []byte(`{"Version":1}`)
	if err := os.WriteFile(f, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CASTLEKEEP_PASSWORD", "bobs-password")

	// No flags, plain file: stays plain.
	if rk, sk, err := passwordFor(f, "bob", false, false); err != nil || rk != nil || sk != nil {
		t.Fatalf("plain, no flags: %v %v %v", rk, sk, err)
	}
	// -password on a plain file: a key to save with, and a copy of the old file.
	_, sk, err := passwordFor(f, "bob", true, false)
	if err != nil || sk == nil {
		t.Fatalf("protect: %v", err)
	}
	copies, _ := filepath.Glob(f + ".unprotected-*")
	if len(copies) != 1 {
		t.Fatalf("copies of the old file: %v", copies)
	}
	sealed, _ := sk.Seal(plain)
	os.WriteFile(f, sealed, 0o600)
	// A sealed file opens with its password, with or without -password.
	rk, sk2, err := passwordFor(f, "bob", false, false)
	if err != nil || rk == nil || sk2 == nil {
		t.Fatalf("sealed: %v", err)
	}
	if got, err := ReadSaved(f, rk); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("read back: %v %q", err, got)
	}
	// -remove-password: read with the key, save plain.
	if rk, sk, err := passwordFor(f, "bob", false, true); err != nil || rk == nil || sk != nil {
		t.Fatalf("remove: %v %v", sk, err)
	}
	// The wrong password is refused.
	t.Setenv("CASTLEKEEP_PASSWORD", "someone-else")
	if _, _, err := passwordFor(f, "bob", false, false); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
}
