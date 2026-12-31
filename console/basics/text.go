package basics

// Small checks on text. Go's regexp package says them shorter, but it would be
// a tenth of a megabyte more in the browser wallet's download for just these.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Only: ok holds for every byte of s.
func Only(s string, ok func(c byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func IsDigit(c byte) bool  { return c >= '0' && c <= '9' }
func IsSmall(c byte) bool  { return c >= 'a' && c <= 'z' }
func IsLetter(c byte) bool { return IsSmall(c) || c >= 'A' && c <= 'Z' }
func IsHexed(c byte) bool  { return IsDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// IsEVMAddr: 0x and 40 hex digits.
func IsEVMAddr(s string) bool {
	return len(s) == 42 && s[:2] == "0x" && Only(s[2:], IsHexed)
}

// After is what follows start in s, up to the first of the characters in ends
// (or to the end); "" if start isn't there.
func After(s, start, ends string) string {
	_, s, _ = strings.Cut(s, start)
	if i := strings.IndexAny(s, ends); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// Ago writes a short duration ("8 seconds", "6 minutes").
func Ago(d time.Duration) string {
	switch {
	case d < 2*time.Second:
		return "a second"
	case d < 2*time.Minute:
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}

// FmtTrail writes a trailing distance (hundredths of a percent): "5%", "2.5%".
func FmtTrail(t int64) string {
	s := fmt.Sprintf("%d.%02d", t/100, t%100)
	for s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	return strings.TrimSuffix(s, ".") + "%"
}

// FmtRate writes a rate: "0.5%".
func FmtRate(rate int64) string { return FmtTrail(rate) }

func Abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// FmtPercent writes hundredths of a percent as a percentage ("0.5%").
func FmtPercent(bp int64) string {
	return strconv.FormatFloat(float64(bp)/100, 'f', -1, 64) + "%"
}

func MustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }

func ShortHex(s string) string {
	if len(s) > 14 {
		return s[:8] + "…" + s[len(s)-4:]
	}
	return s
}

func Hash32(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

// OverPrice: the exchange's price is above the most the user pays.
type OverPrice struct{ Price, Most int64 }

func (e OverPrice) Error() string {
	return fmt.Sprintf("The price is %s now, above the most you set (%s).", FmtPrice(e.Price), FmtPrice(e.Most))
}
func (e OverPrice) Unwrap() error { return ErrUser }

// FmtCash writes cents in full: $1,234.56. (FmtUSD leaves the cents out.)
func FmtCash(cents int64) string { return fmt.Sprintf("%s.%02d", FmtUSD(cents), cents%100) }

// ShortText is one plain line of at most most letters: nothing invisible, and
// nothing that turns the text around.
func ShortText(s string, most int) string {
	var out []rune
	for _, c := range strings.ToValidUTF8(s, "") {
		switch {
		case c == '\n' || c == '\t' || c == '\r':
			c = ' '
		case unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029':
			continue
		}
		if out = append(out, c); len(out) == most {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// Plural is "1 vault" or "2 vaults".
func Plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// CleanCode drops spaces and dashes ("123 456").
func CleanCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, code)
}
