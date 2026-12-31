package basics

import (
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

type KeyHex string

func KeyRec(k *btcec.PrivateKey) KeyHex {
	if k == nil {
		return ""
	}
	return KeyHex(hex.EncodeToString(k.Serialize()))
}

func (h KeyHex) Key() (*btcec.PrivateKey, error) {
	b, err := hex.DecodeString(string(h))
	if err != nil || len(b) != 32 {
		return nil, errors.New("a saved key is damaged")
	}
	k, _ := btcec.PrivKeyFromBytes(b)
	return k, nil
}

// KeySign signs digest with an account's key (rules.KeySigned checks it); nil if
// it can't. A vault's keys only sign in rules/.
func KeySign(k *btcec.PrivateKey, digest []byte) []byte {
	sig, err := schnorr.Sign(k, digest)
	if err != nil {
		return nil
	}
	return sig.Serialize()
}

// SortBy sorts a slice by a string key, so saved files keep a stable order.
func SortBy[T any](s []T, key func(T) string) {
	sort.Slice(s, func(i, j int) bool { return key(s[i]) < key(s[j]) })
}

func ValidName(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return len(s) <= 32
}

func JSONStr(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

const AcctLockMax = time.Hour

const acctUserMin = 3

const acctUserMax = 24

// AcctUser checks a username and answers its key: the lower-case form, so
// "Sam" and "sam" are the same account.
func AcctUser(user string) (string, error) {
	user = strings.TrimSpace(user)
	if n := len(user); n < acctUserMin || n > acctUserMax || !ValidName(user) {
		return "", UserErr("A username has %d to %d letters, digits, - or _.", acctUserMin, acctUserMax)
	}
	return strings.ToLower(user), nil
}

// The recovery code: 100 random bits as 20 letters and digits in fives.
var CodeEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

func WaitText(d time.Duration) string {
	if m := int(d.Round(time.Minute) / time.Minute); m > 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "a minute"
}
