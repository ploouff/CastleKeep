package main

// Small checks on text. Go's regexp package says them shorter, but it would be
// a tenth of a megabyte more in the browser wallet's download for just these.

import "strings"

// only: ok holds for every byte of s.
func only(s string, ok func(c byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isSmall(c byte) bool  { return c >= 'a' && c <= 'z' }
func isLetter(c byte) bool { return isSmall(c) || c >= 'A' && c <= 'Z' }
func isHexed(c byte) bool  { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// isEVMAddr: 0x and 40 hex digits.
func isEVMAddr(s string) bool {
	return len(s) == 42 && s[:2] == "0x" && only(s[2:], isHexed)
}

// after is what follows start in s, up to the first of the characters in ends
// (or to the end); "" if start isn't there.
func after(s, start, ends string) string {
	_, s, _ = strings.Cut(s, start)
	if i := strings.IndexAny(s, ends); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
