package basics

// Secrets: the one place that makes random ones, stretches a password, locks
// data with a key and compares a secret with the right one. (TestMap fails if
// another file starts to do one of these itself: MAP.md.)

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"

	"golang.org/x/crypto/scrypt"
)

// Random makes n bytes nobody can guess. A computer that can't make any is no
// place to go on.
func Random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func NewToken() string { return hex.EncodeToString(Random(24)) }

func NewID() string { return hex.EncodeToString(Random(8)) }

// SameSecret compares what somebody sent with the right secret. It takes just as
// long whether nothing is right or nearly all of it, so there's nothing to learn
// from the time.
func SameSecret(right, got string) bool {
	return subtle.ConstantTimeCompare([]byte(right), []byte(got)) == 1
}

// MacOf makes a key's own value for label: from it nobody finds the key, nor the
// value for another label.
func MacOf(key []byte, label string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(label))
	return h.Sum(nil)
}

// How much work one try at a password is (about a tenth of a second on a computer).
const StretchN, StretchR, StretchP = 32768, 8, 1

// Stretch makes a key out of a password.
func Stretch(password, salt []byte) ([]byte, error) {
	return StretchAs(password, salt, StretchN, StretchR, StretchP)
}

// StretchAs is Stretch with the settings a file was made with.
func StretchAs(password, salt []byte, n, r, p int) ([]byte, error) {
	return scrypt.Key(password, salt, n, r, p, 32)
}

// LockStart is how many bytes at the start of a locked text are its random start
// (some files keep the two apart).
const LockStart = 12

func locker(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Lock locks plain with key (AES-256-GCM). what says what it is, so a locked
// text can't pass for another one: Unlock has to be told the same.
func Lock(key, plain []byte, what string) ([]byte, error) {
	g, err := locker(key)
	if err != nil {
		return nil, err
	}
	start := Random(LockStart)
	return g.Seal(start, start, plain, []byte(what)), nil
}

// Unlock opens what Lock made. It says no to a wrong key, a changed text and a
// text that's something else.
func Unlock(key, locked []byte, what string) ([]byte, bool) {
	g, err := locker(key)
	if err != nil || len(locked) < LockStart {
		return nil, false
	}
	plain, err := g.Open(nil, locked[:LockStart], locked[LockStart:], []byte(what))
	return plain, err == nil
}
