package basics

import (
	"errors"
	"fmt"
	"strings"

	http "castlekeep-console/nethttp"
)

const TooMany = "Too many requests from your address. Slow down and try again in a moment."

const TooManyWallet = "Too many requests from your wallet. Slow down and try again in a moment."

// LimitErr is a refusal because of a limit on how often (shown with
// 429 Too Many Requests, so a program knows to wait and try again).
type LimitErr string

func (e LimitErr) Error() string { return string(e) }

func IsLimit(err error) bool {
	var l LimitErr
	return errors.As(err, &l)
}

// SizeText writes a size for people: 16 MB, 300 KB, 200 bytes.
func SizeText(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

const (
	QuietMost  = 50 // quiet Bitcoin and Litecoin vaults looked at per round between blocks
	PublicMost = 8  // quiet vaults on a public network read at a time, at least
)

// DownErr: a coin's node isn't answering, so a request about a vault there
// isn't looked at (it would hold up everyone for half a minute). It's no
// refusal: something asked before may have happened, and the wallet asks again.
type DownErr string

func (e DownErr) Error() string { return string(e) }
func (e DownErr) Unwrap() error { return ErrUser }

// SaidErr is an answer other than yes, with its HTTP status.
type SaidErr struct {
	Code int
	error
}

func (e SaidErr) Unwrap() error { return e.error }

// lostErr is a request without an answer: it may or may not have been carried out.
type lostErr struct{ error }

func Unanswered(err error) error         { return lostErr{err} }
func Answered(code int, err error) error { return SaidErr{code, err} }

func (e lostErr) Unwrap() error { return e.error }

// Refused says whether the other program clearly said no, so what was asked
// didn't happen. No answer isn't a no, and nor is a web server's "try later".
func Refused(err error) bool {
	var s SaidErr
	return errors.As(err, &s) && s.Code >= 400 && s.Code < 500
}

// Lost says whether no answer came.
func Lost(err error) bool {
	var l lostErr
	var s SaidErr
	return errors.As(err, &l) || errors.As(err, &s) && s.Code >= 500
}

// Dot ends a sentence that may already have ended.
func Dot(s string) string {
	if strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

// Unreachable: nobody was there, or only the web server in front of it.
func Unreachable(err error) bool {
	var l lostErr
	var s SaidErr
	return errors.As(err, &l) && strings.Contains(err.Error(), "Couldn't reach") ||
		errors.As(err, &s) && s.Code >= http.StatusBadGateway && s.Code <= http.StatusGatewayTimeout
}

// NotThere: the server doesn't know the request at all.
func NotThere(err error) bool {
	var s SaidErr
	return errors.As(err, &s) && s.Code == http.StatusNotFound
}
